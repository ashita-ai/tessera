package discovery_test

import (
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func markerWorkloads(names ...string) string {
	var yaml string
	for _, name := range names {
		yaml += "---\napiVersion: apps/v1\nkind: Deployment\nmetadata: {name: " + name + "}\n"
	}
	return yaml
}

func TestMarkerWorkloadSourceOwnership(t *testing.T) {
	workloads := markerWorkloads("catalog", "portal", "reports", "seed", "sidecar")
	for _, manifest := range []string{"env/local/resources.yaml", "src/workloads.yaml", "deploy/apps.yaml"} {
		t.Run(manifest, func(t *testing.T) {
			r := markerApps(t, map[string]string{
				manifest:                           workloads,
				"src/sales/catalog/pyproject.toml": "[project]\nname='catalog'\n",
				"src/sales/catalog/Dockerfile":     "FROM scratch",
				"src/sales/catalog/catalog.py": `app = Flask(__name__)
@app.get("/items")
def items(): pass`,
				"src/sales/catalog/k8s/base.yaml":          markerWorkloads("catalog"),
				"src/portal/package.json":                  `{"scripts":{"start":"node server.js"}}`,
				"src/portal/client.js":                     `fetch("http://catalog/items")`,
				"src/jobs/reports/pom.xml":                 "<project/>",
				"src/jobs/reports/src/main/java/Main.java": "class Main {}",
				"src/jobs/lib/pom.xml":                     "<project/>",
				"src/jobs/seed/Dockerfile":                 "FROM scratch",
				"tests/catalog/Dockerfile":                 "FROM scratch",
			})
			checkMarkerNames(t, r, "catalog", "portal", "reports", "seed", "sidecar")
			roots := map[string]string{
				"catalog": "src/sales/catalog", "portal": "src/portal",
				"reports": "src/jobs/reports", "seed": "src/jobs/seed",
			}
			for _, s := range r.Services {
				if root, ok := roots[s.Name]; ok && (s.RootPath != root || s.Source != "kubernetes") {
					t.Errorf("expected Kubernetes workload %s at %q, got %+v", s.Name, root, s)
				}
			}
			if r.Services[0].Language != "python" || r.Services[2].Language != "java" {
				t.Errorf("wrong project languages: %+v", r.Services)
			}
			called := slices.ContainsFunc(r.Dependencies, func(d domain.InferredDepInfo) bool {
				return d.Consumer == "portal" && d.Producer == "catalog" &&
					d.OperationKey == "GET /items" && d.Evidence == "src/portal/client.js:1"
			})
			if !called || r.RouteLocations["catalog"]["GET /items"] != "src/sales/catalog/catalog.py:2" {
				t.Fatalf("wrong route ownership: %+v %+v", r.RouteLocations, r.Dependencies)
			}
		})
	}
}

func TestMarkerWorkloadAmbiguousProjects(t *testing.T) {
	for _, root := range []string{"", "overlays/active"} {
		manifest := "deploy/apps.yaml"
		if root != "" {
			manifest = root + "/apps.yaml"
		}
		r := markerApps(t, map[string]string{
			manifest:               markerWorkloads("store"),
			"new/store/Dockerfile": "FROM scratch",
			"new/store/index.js":   `app.get("/new", read)`,
			"old/store/Dockerfile": "FROM scratch",
			"old/store/app.py":     "@app.get('/old')\ndef get(): pass",
		})
		checkMarkerNames(t, r, "store")
		if r.Services[0].RootPath != root || r.Services[0].Language != "" || len(r.RouteLocations["store"]) > 0 {
			t.Fatalf("duplicate projects attributed to one workload: %+v %+v", r.Services, r.RouteLocations)
		}
	}
}

func TestMarkerWorkloadDoesNotClaimGenericPackageName(t *testing.T) {
	r := markerApps(t, map[string]string{
		"overlays/live/apps.yaml": markerWorkloads("app"),
		"src/app/package.json":    `{"name":"checkout","scripts":{"start":"node server.js"}}`,
		"src/app/server.js":       `app.get("/orders", read)`,
	})
	checkMarkerNames(t, r, "app", "checkout")
	if r.Services[0].RootPath != "overlays/live" || r.RouteLocations["checkout"]["GET /orders"] != "src/app/server.js:1" {
		t.Fatalf("generic directory shadowed named package: %+v %+v", r.Services, r.RouteLocations)
	}
}

func TestMarkerWorkloadPreservesOwnedSources(t *testing.T) {
	r := markerApps(t, map[string]string{
		"overlays/live/apps.yaml":        markerWorkloads("catalog", "gateway", "agent", "queue"),
		"services/catalog/app.js":        `app.get("/catalog", read)`,
		"old/catalog/Dockerfile":         "FROM scratch",
		"old/catalog/routes.js":          `app.get("/legacy", read)`,
		"packages/shop/tessera.yaml":     "service: gateway\n",
		"packages/shop/app.js":           `app.get("/orders", read)`,
		"packages/shop/agent/Dockerfile": "FROM scratch",
		"packages/shop/agent/app.js":     `app.get("/jobs", read)`,
		"old/gateway/Dockerfile":         "FROM scratch",
		"compose.yaml":                   "services:\n  queue: {build: ./worker}\n",
		"old/queue/Dockerfile":           "FROM scratch",
	})
	checkMarkerNames(t, r, "agent", "catalog", "gateway", "queue")
	want := map[string]string{"agent": "overlays/live", "catalog": "services/catalog", "gateway": "packages/shop", "queue": "worker"}
	for _, s := range r.Services {
		if s.Kind != domain.NodeService || s.RootPath != want[s.Name] {
			t.Fatalf("lost existing source ownership: %+v", s)
		}
	}
	if len(r.RouteLocations["catalog"]) != 1 || r.RouteLocations["gateway"]["GET /jobs"] != "packages/shop/agent/app.js:1" {
		t.Fatalf("workload took routes from another project: %+v", r.RouteLocations)
	}
}
