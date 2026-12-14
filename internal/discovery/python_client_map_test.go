package discovery_test

import (
	"strings"
	"testing"
)

func TestPythonConfiguredClientMatchesServiceAndRoute(t *testing.T) {
	files := map[string]string{
		"deploy/app.yaml": strings.Replace(directory, "/private-path", "", 1) + "---\n" + lookupPod + "---\n" + repoService + "---\n" + repoWorkload,
		"services/reader/app.py": `import requests
def factory():
    app = Flask(__name__)
    def adjust(item):
        url = "{}/{}".format(app.config["ITEMS"], item)
        requests.post(url=url, timeout=10)
        requests.post("https://unrelated.example/items/123")
    app.config["ITEMS"] = "{}/items".format(os.getenv("CHECKOUT_API_ADDR"))
    return app`,
		"services/stock/index.js":   "router.post('/items/:sku', save)",
		"services/other/index.js":   "router.post('/items/:id', save)",
		"services/other/Dockerfile": "FROM scratch\n",
	}
	r := markerApps(t, files)
	links := 0
	for _, dep := range r.Dependencies {
		if dep.OperationKey == "*" {
			continue
		}
		if dep.Source != "code:http" || dep.Evidence != "services/reader/app.py:6" ||
			dep.Consumer != "reader" || dep.Producer != "stock" || dep.OperationKey != "POST /items/{sku}" {
			t.Fatalf("unexpected operation %+v", dep)
		}
		links++
	}
	if links != 1 {
		t.Fatalf("expected one resolved request, got %+v", r.Dependencies)
	}

	files["deploy/app.yaml"] = directory + "---\n" + lookupPod + "---\n" + repoService + "---\n" + repoWorkload
	for _, dep := range markerApps(t, files).Dependencies {
		if dep.OperationKey != "*" {
			t.Fatalf("base URL has an unverified path: %+v", dep)
		}
	}
}
