package discovery_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func markerApps(t *testing.T, files map[string]string) *discovery.AutoDetectResult {
	t.Helper()
	root := t.TempDir()
	for file, content := range files {
		mustWriteFile(t, filepath.Join(root, file), content)
	}
	r, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func checkMarkerNames(t *testing.T, r *discovery.AutoDetectResult, want ...string) {
	t.Helper()
	var names []string
	for _, s := range r.Services {
		if s.Kind == domain.NodeService {
			names = append(names, s.Name)
		}
	}
	if !slices.Equal(names, want) {
		t.Fatalf("application names = %q, expected %q", names, want)
	}
}

func TestNestedPackagesNeedLaunchEvidence(t *testing.T) {
	r := markerApps(t, map[string]string{
		"extensions/search/pyproject.toml": `[project]
name = "search"
description = "Plugin for uvicorn applications"
dependencies = ["httpx"]
[project.optional-dependencies]
test = ["uvicorn"]
[project.entry-points."plugins"]
search = "plugin:main"`,
		"extensions/search/plugin.py": `@app.get("/private")
def private(): pass`,
		"translations/requirements.txt":    "babel\n",
		"packages/formatters/package.json": `{"name":"formatters","main":"dist/index.js","scripts":{"build":"tsc","test":"node --test"},"dependencies":{"redis":"4.0.0"}}`,
		"packages/formatters/src/index.ts": `router.get("/unrelated", fn); fetch("http://catalog/v1/books")`,
		"packages/tooling/package.json":    `{"name":"tooling","exports":"./src/lib.js","bin":"./build.js"}`,
		"modules/wire/go.mod":              "module example.org/wire\n",
		"modules/wire/main.go":             "package wire\nfunc Register(){ mux.HandleFunc(\"GET /wire\", fn) }",
		"catalog/go.mod":                   "module example.org/catalog\n",
		"catalog/cmd/web/main.go":          "package main\nfunc main(){mux.HandleFunc(\"GET /v1/books\",handler)}",
	})
	checkMarkerNames(t, r, "catalog")
	if len(r.Services) != 1 || len(r.Dependencies) != 0 {
		t.Fatalf("library attributed to application: %+v %+v", r.Services, r.Dependencies)
	}
	if got := r.Services[0].RuntimeNeeds.ExposedRoutes; !slices.Equal(got, []string{"GET /v1/books"}) {
		t.Fatalf("incorrect route ownership %q", got)
	}
}

func TestMarkerLaunchAndExplicitOwnership(t *testing.T) {
	r := markerApps(t, map[string]string{
		"workspace/package.json":               `{"workspaces":["*"],"scripts":{"start":"npm run start --workspaces"}}`,
		"workspace/dash/package.json":          `{"workspaces":["plugins/*"],"scripts":{"dev-server":"webpack serve"}}`,
		"workspace/dash/widget/package.json":   `{"name":"widget","main":"index.js"}`,
		"workspace/dash/widget/vite.config.ts": `export default {build:{lib:{entry:"index.ts"}}}`,
		"workspace/dash/worker/package.json":   `{"scripts":{"start":"node server.js"}}`,
		"workspace/cli/package.json":           `{"name":"cli","bin":{"example":"bin/main.js"}}`,
		"workspace/orders/package.json":        `{"name":"orders"}`,
		"workspace/orders/src/server.ts":       `app.listen(4100)`,
		"addons/search/pyproject.toml":         "[project]\nname='search'\ndependencies=['uvicorn>=1']\n",
		"addons/explicit/pyproject.toml":       "[project]\nname='library'\n",
		"addons/explicit/tessera.yaml":         "service: declared\n",
		"addons/explicit/routes.py":            "@router.get('/v1/products')\ndef list(): pass\n",
		"addons/mail/requirements.txt":         "flask\n",
		"addons/mail/app.py":                   "app = Flask(__name__)\n",
		"addons/job/Dockerfile":                "FROM scratch\n",
		"addons/job/pyproject.toml":            "[project]\nname='job'\n",
		"tools/toolshed/package.json":          `{"bin":"./bin/tool.js"}`,
		"tools/monitor/Dockerfile":             "FROM scratch\n",
		"templates/generic/package.json":       `{"name":"{{PACKAGE}}","scripts":{"start":"node index.js"}}`,
	})
	checkMarkerNames(t, r, "cli", "dash", "declared", "job", "mail", "monitor", "orders", "search", "worker")
	if r.RouteLocations["declared"]["GET /v1/products"] != "addons/explicit/routes.py:1" {
		t.Fatalf("explicit root lost: %+v", r.RouteLocations)
	}
}

func TestMarkerRootAndNestedOwnership(t *testing.T) {
	r := markerApps(t, map[string]string{
		"go.mod":                      "module example.org/backend\n",
		"main.go":                     "package main\nfunc main(){mux.HandleFunc(\"GET /v2/books\",handler)}",
		"ui/package.json":             `{"scripts":{"dev":"vite"}}`,
		"ui/client.ts":                `fetch('/v2/books')`,
		"plugins/unused/package.json": `{"main":"./index.js"}`,
		"plugins/unused/index.js":     `fetch('/v2/books')`,
	})
	checkMarkerNames(t, r, "backend", "ui")
	if len(r.Dependencies) != 1 || r.Dependencies[0].Consumer != "ui" || r.Dependencies[0].Producer != "backend" {
		t.Fatalf("wrong ownership: %+v", r.Dependencies)
	}
	r = markerApps(t, map[string]string{"go.mod": "module example.org/standalone\n"})
	checkMarkerNames(t, r, "standalone")
	r = markerApps(t, map[string]string{"modules/formatters/go.mod": "module example.org/formatters\n", "modules/formatters/lib.go": "package formatters\n"})
	checkMarkerNames(t, r)
}

func TestMarkerNestedBuildContext(t *testing.T) {
	r := markerApps(t, map[string]string{
		"compose.yaml":                    "services:\n  pricing:\n    build: .\n",
		"projects/pricing/src/Dockerfile": "FROM scratch\n",
	})
	checkMarkerNames(t, r, "pricing")
}

func TestMarkerOwnershipWithLocalContracts(t *testing.T) {
	root := t.TempDir()
	write := func(f, s string) { mustWriteFile(t, filepath.Join(root, f), s) }
	const spec = "openapi: 3.0.3\ninfo: {title: Document, version: '1'}\npaths:\n"
	write("services/catalog/api.yml", spec+"  /v2/products:\n    get: {}\n")
	write("plugins/usage/pyproject.toml", "[project]\nname='usage'\n")
	write("plugins/usage/frontend/api.ts", "fetch('/v2/products')")
	write("plugins/usage/docs/openapi.yaml", spec+"  /v2/stats:\n    get: {}\n")
	write("plugins/util/pyproject.toml", "[project]\nname='util'\n")
	r, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkMarkerNames(t, r, "catalog", "usage")
	if len(r.Specs) != 2 || r.Specs[1].ServiceName != "usage" || len(r.Dependencies) != 1 || r.Dependencies[0].Consumer != "usage" || r.Dependencies[0].OperationKey != "GET /v2/products" {
		t.Fatalf("package contract and caller lost: %+v %+v", r.Specs, r.Dependencies)
	}
	r, err = discovery.AutoDetect(root, []string{"services"})
	if err != nil {
		t.Fatal(err)
	}
	checkMarkerNames(t, r, "catalog")
	if len(r.Dependencies) > 0 {
		t.Fatalf("filtered library leaked a call: %+v", r.Dependencies)
	}
}

func TestMarkerSharedBuildContextOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, root, compose, file, want string
	}{
		{"exact project", "store", "  runner: {build: .}\n  store: {build: .}\n", "docs/static/resources/openapi.yaml", "store"},
		{"project fallback", "suite", "  worker: {build: .}\n  scheduler: {build: .}\n", "openapi.yaml", "suite"},
		{"nearest path", "suite", "  billing: {build: ./src}\n  worker: {build: ./src}\n", "src/billing/worker/openapi.yaml", "worker"},
		{"exact file", "suite", "  billing: {build: ./src}\n  worker: {build: ./src}\n", "src/billing/worker.yaml", "worker"},
		{"shared nested root", "suite", "  worker: {build: ./bundle}\n  scheduler: {build: ./bundle}\n", "bundle/public/openapi.yaml", "public"},
		{"infrastructure names", "suite", "  cache: {image: 'redis:7'}\n  backend: {build: .}\n", "cache.yaml", "backend"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), tc.root)
			mustWriteFile(t, filepath.Join(root, "compose.yaml"), "services:\n"+tc.compose)
			mustWriteFile(t, filepath.Join(root, tc.file), "openapi: 3.0.3\npaths:\n  /v1/books:\n    get: {}\n")
			mustWriteFile(t, filepath.Join(root, filepath.Dir(tc.file), "routes.go"), "package svc\nfunc register(){mux.HandleFunc(\"GET /v1/books\",handler)}")
			for range 4 {
				r, err := discovery.AutoDetect(root, nil)
				if err != nil {
					t.Fatal(err)
				}
				if len(r.Specs) != 1 || r.Specs[0].ServiceName != tc.want || len(r.RouteLocations[tc.want]) == 0 {
					t.Fatalf("expected %s to own both the contract and routes: %+v %+v", tc.want, r.Specs, r.RouteLocations)
				}
			}
		})
	}
}
