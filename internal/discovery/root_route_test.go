package discovery_test

import (
	"testing"
)

func TestRootRegistrationsAndCallers(t *testing.T) {
	res := markerApps(t, map[string]string{
		"services/vote/app.py": `from flask import Flask
app = Flask(__name__)
@app.route("/", methods=["POST", "GET"])
def vote(): pass`,
		"services/result/app.js": "app.get('/', (req, res) => res.send('results'))",
		"services/metrics/routes.go": `package metrics
func serve() {
	mux.HandleFunc("GET /", catchAll)
	mux.HandleFunc("POST /{$}", exact)
}`,
		"services/browser/index.js": `fetch("/")
fetch("https://result/")`,
	})
	for _, check := range []struct{ name, key, source string }{
		{"vote", "GET /", "services/vote/app.py:3"},
		{"vote", "POST /", "services/vote/app.py:3"},
		{"result", "GET /", "services/result/app.js:1"},
		{"metrics", "GET /", ""},
		{"metrics", "POST /", "services/metrics/routes.go:4"},
	} {
		for _, service := range res.Services {
			if service.Name == check.name && (service.RuntimeNeeds == nil || service.RuntimeNeeds.RouteLocations[check.key] != check.source) {
				t.Errorf("registration missing from %s service details for %s", check.name, check.key)
			}
		}
		if got := res.RouteLocations[check.name][check.key]; got != check.source {
			t.Errorf("%s %s at %q, expected %q", check.name, check.key, got, check.source)
		}
	}
	matched := 0
	for _, dep := range res.Dependencies {
		if dep.OperationKey == "*" {
			continue
		}
		if dep.Consumer != "browser" || dep.Producer != "result" || dep.OperationKey != "GET /" || dep.Evidence != "services/browser/index.js:2" {
			t.Errorf("unexpected relationship %+v", dep)
		}
		matched++
	}
	if matched != 1 {
		t.Fatalf("wanted the addressed GET / only: %+v", res.Dependencies)
	}
}

func TestBareRootDoesNotIdentifyServer(t *testing.T) {
	res := markerApps(t, map[string]string{
		"services/api/main.js":   "app.get('/',landing)",
		"services/other/main.js": "fetch('/')",
	})
	if len(res.Dependencies) > 0 {
		t.Fatalf("bare root matched an unrelated server: %+v", res.Dependencies)
	}
}

func TestComposeTestOverridesStaySeparate(t *testing.T) {
	const stack = "services:\n  shop: {image: shop, depends_on: [stock]}\n  stock: {image: stock}\n"
	const tests = "services:\n  runner: {image: runner, depends_on: [shop]}\n  shop: {image: shop, depends_on: [fake]}\n  fake: {image: fake}\n"
	for _, fixture := range []string{"apps-internal/docker-compose.test.yml", "compose-ci.yaml", "compose.e2e.yml"} {
		t.Run(fixture, func(t *testing.T) {
			r := markerApps(t, map[string]string{"compose.yaml": stack, fixture: tests, "compose.testingground.yml": "services:\n  testingground: {image: aux}\n"})
			checkMarkerNames(t, r, "shop", "stock", "testingground")
			if len(r.Dependencies) != 1 || r.Dependencies[0].Consumer != "shop" || r.Dependencies[0].Producer != "stock" {
				t.Fatalf("test-only dependencies: %+v", r.Dependencies)
			}
		})
	}
	for _, files := range []map[string]string{
		{"docker-compose.test.yaml": tests},
		{"compose.yaml": "unrelated: document", "compose.test.yml": tests},
		{"other/compose.yaml": "services:\n  fake: {image: fake}\n", "project/compose.test.yml": tests},
	} {
		checkMarkerNames(t, markerApps(t, files), "fake", "runner", "shop")
	}
}
