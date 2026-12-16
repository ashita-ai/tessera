package discovery_test

import (
	"encoding/json"
	"strings"
	"testing"
)

const directory = `apiVersion: v1
kind: ConfigMap
metadata: {name: private-directory, namespace: retail}
data:
  CHECKOUT_API_ADDR: "http://shop-public:8080/private-path"
  UNREAD_ADDR: "unused:9090"
  BAD_ADDR: "https://private-user:private-pass@shop-public"
  EXTERNAL_ADDR: "shop-public.retail.svc.example.com"
  PRIVATE_PASSWORD: "private-password"
`

const lookupPod = `apiVersion: apps/v1
kind: Deployment
metadata: {name: reader, namespace: retail}
spec:
  template:
    spec:
      containers:
      - name: reader
        envFrom:
        - configMapRef: {name: private-directory}
`

func TestRepoConfigSourceLookups(t *testing.T) {
	for _, test := range []struct{ file, src string }{
		{"main.go", "package main\nvar server=os.Getenv(\"CHECKOUT_API_ADDR\")"},
		{"raw.go", "package main\nvar a, b, c = `C:\\`, `${x`, '\"'; var s = os.Getenv(`CHECKOUT_API_ADDR`)"},
		{"frontend.py", "# os.getenv('UNREAD_ADDR')\nuri = os.environ.get('CHECKOUT_API_ADDR')"},
		{"App.java", "// @Value(\"http://${UNREAD_ADDR}\")\n@Value(\"http://${CHECKOUT_API_ADDR}/items\")"},
		{"index.ts", "// process.env.UNREAD_ADDR\nconst api=process.env.CHECKOUT_API_ADDR"},
	} {
		t.Run(test.file, func(t *testing.T) {
			src := "services/reader/" + test.file
			r := markerApps(t, map[string]string{
				"deploy/workloads.yaml": lookupPod + "---\n" + repoWorkload + "---\n" + repoService,
				"deploy/zzz.yaml":       directory,
				"deploy/cache.yaml":     "apiVersion: v1\nkind: Service\nmetadata: {name: unused, namespace: retail}\n",
				src:                     test.src,
			})
			if len(r.Dependencies) != 1 {
				t.Fatalf("expected one dependency: %+v", r.Dependencies)
			}
			dep := r.Dependencies[0]
			if dep.Consumer != "reader" || dep.Producer != "stock" || dep.Source != "code:env" || dep.OperationKey != "*" || dep.Evidence != src+":2" {
				t.Fatalf("wrong binding %+v", dep)
			}
			body, err := json.Marshal(r)
			if err != nil || strings.Contains(string(body), "private-") {
				t.Fatal("configuration data in discovery result")
			}
		})
	}
}

func TestRepoConfigReferenceScope(t *testing.T) {
	const ref = "        - configMapRef: {name: private-directory}\n"
	const explicit = "        env:\n        - name: CHECKOUT_API_ADDR\n          valueFrom: {configMapKeyRef: {name: private-directory, key: CHECKOUT_API_ADDR}}\n"
	read := "os.getenv('CHECKOUT_API_ADDR')"
	for _, test := range []struct {
		name, dir, config, pod, source string
		want                           int
	}{
		{"explicit", "deploy", directory, strings.Replace(lookupPod, "        envFrom:\n"+ref, explicit, 1), read, 1},
		{"prefix", "deploy", directory, strings.Replace(lookupPod, ref, "        - prefix: SANDBOX_\n          configMapRef: {name: private-directory}\n", 1), "os.environ['SANDBOX_CHECKOUT_API_ADDR']", 1},
		{"wrong namespace", "deploy", strings.ReplaceAll(directory, "retail", "sandbox"), lookupPod, read, 0},
		{"wrong overlay", "staging", directory, lookupPod, read, 0},
		{"shared only", "deploy", directory, lookupPod, "pass", 0},
		{"credentials or external", "deploy", directory, lookupPod, "os.getenv('BAD_ADDR')\nos.getenv('EXTERNAL_ADDR')", 0},
		{"duplicate config", "deploy", directory + "---\n" + directory, lookupPod, read, 0},
		{"later secret", "deploy", directory, lookupPod + "        - secretRef: {name: private-secret}\n", read, 0},
		{"explicit override", "deploy", directory, lookupPod + "        env: [{name: CHECKOUT_API_ADDR, value: 'https://outside.example.org'}]\n", read, 0},
		{"comment only", "deploy", directory, lookupPod, "# " + read, 0},
		{"docstring only", "deploy", directory, lookupPod, "\"\"\"" + read + "\"\"\"", 0},
		{"dynamic", "deploy", directory, lookupPod, "os.getenv('CHECKOUT_API_ADDR' + suffix)", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := markerApps(t, map[string]string{
				test.dir + "/address.yaml": test.config,
				"deploy/workloads.yaml":    test.pod + "---\n" + repoWorkload + "---\n" + repoService,
				"services/reader/main.py":  test.source,
			})
			if len(r.Dependencies) != test.want {
				t.Fatalf("got %+v", r.Dependencies)
			}
		})
	}
}

func TestRepoConfigOverlays(t *testing.T) {
	files := map[string]string{
		"deploy/all.yaml":         directory + "---\n" + lookupPod + "---\n" + repoService + "---\n" + repoWorkload,
		"base/web.yaml":           lookupPod,
		"services/reader/main.py": "os.environ['CHECKOUT_API_ADDR']",
	}
	r := markerApps(t, files)
	if len(r.Dependencies) != 1 || r.Dependencies[0].Producer != "stock" {
		t.Fatalf("an incomplete overlay hid a configured dependency: %+v", r.Dependencies)
	}
	files["base/config.yaml"] = strings.Replace(directory, "shop-public:8080", "other:8080", 1)
	files["base/other.yaml"] = "apiVersion: v1\nkind: Service\nmetadata: {name: other, namespace: retail}\n"
	r = markerApps(t, files)
	if len(r.Dependencies) != 0 {
		t.Fatalf("conflicting overlays assigned a target: %+v", r.Dependencies)
	}
}

func TestRepositoryDatabaseAddress(t *testing.T) {
	const hosts = `apiVersion: v1
kind: ConfigMap
metadata: {name: private-directory, namespace: retail}
data:
  ORDERS_DB_URI: "postgresql://test-user:test-placeholder@shop-public:5432/private-path"
  SPRING_DATASOURCE_URL: "jdbc:postgresql://shop-public:5432/private-path"
`
	const java = `class Startup {
	private static final String[] ENV = {"VERSION", "SPRING_DATASOURCE_URL"};
	void start() {
		for (String key : ENV) {
			String value = System.getenv(key);
		}
	}
}`
	for _, tc := range []struct {
		name, file, src string
		matched         bool
	}{
		{"database driver", "reader.py", "import psycopg2\nos.getenv('ORDERS_DB_URI')", true},
		{"required variables", "Startup.java", java, true},
		{"unused list", "Startup.java", strings.Replace(java, "System.getenv(key)", "other(key)", 1), false},
		{"wrong variable", "Startup.java", strings.Replace(java, "System.getenv(key)", "System.getenv(other)", 1), false},
		{"dynamic", "Startup.java", strings.Replace(java, `"SPRING_DATASOURCE_URL"`, `"SPRING_DATASOURCE_URL"+suffix`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := "services/reader/" + tc.file
			r := markerApps(t, map[string]string{
				"deploy/app.yaml": hosts + "---\n" + repoService + "---\n" + repoWorkload + "---\n" + lookupPod,
				src:               tc.src,
			})
			body, err := json.Marshal(r)
			for _, bad := range []string{"test-user", "test-placeholder", "private-", "postgresql://"} {
				if err != nil || strings.Contains(string(body), bad) {
					t.Fatal("database configuration in discovery result")
				}
			}
			if !tc.matched {
				if len(r.Dependencies) != 0 {
					t.Fatalf("unexpected database %+v", r.Dependencies)
				}
				return
			}
			if len(r.Services) != 2 || len(r.Dependencies) != 1 {
				t.Fatalf("expected only the selected database: %+v %+v", r.Services, r.Dependencies)
			}
			dep := r.Dependencies[0]
			if dep.Consumer != "reader" || dep.Producer != "stock" || dep.Source != "code:database" || dep.Evidence != src+":2" {
				t.Fatalf("bad evidence %+v", dep)
			}
			for _, s := range r.Services {
				if s.Name == "stock" && s.Kind != "database" {
					t.Fatalf("incorrect classification %+v", s)
				}
			}
		})
	}
}
