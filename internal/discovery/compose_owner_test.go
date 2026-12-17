package discovery_test

import (
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestSharedComposeBuildHasSeparatePackageAndContract(t *testing.T) {
	const stack = `services:
  defaults:
    profiles: ["template"]
    volumes: [".:/app"]
  worker:
    extends: defaults
    build: ./backend
  scheduler:
    extends: {service: defaults}
    build: ./backend
  browser:
    build: ./client
`
	const spec = `openapi: 3.0.3
info: {title: Store, version: "1.0"}
paths:
  /orders:
    post:
      responses: {"200": {description: ok}}
`
	files := map[string]string{
		"compose.yaml":              stack,
		"extra/compose.yaml":        "services:\n  defaults:\n    extends: {file: ../compose.yaml, service: defaults}\n",
		"backend/package.json":      `{"name":"store","scripts":{"start":"node index.js"}}`,
		"backend/index.js":          `app.post("/orders", createOrder)`,
		"schema/store-openapi.yaml": spec,
		"client/index.js":           `fetch("/orders", {method:"POST"})`,
	}
	got := markerApps(t, files)
	checkMarkerNames(t, got, "browser", "scheduler", "store", "worker")
	if len(got.Specs) != 1 || got.Specs[0].ServiceName != "store" || got.RouteLocations["store"]["POST /orders"] != "backend/index.js:1" || !slices.ContainsFunc(got.SourceCalls(), func(d domain.InferredDepInfo) bool {
		return d.Consumer == "browser" && d.Producer == "store" && d.OperationKey == "POST /orders"
	}) {
		t.Fatalf("specs %+v routes %+v calls %+v", got.Specs, got.RouteLocations, got.SourceCalls())
	}
	delete(files, "schema/store-openapi.yaml")
	ambiguous := markerApps(t, files)
	checkMarkerNames(t, ambiguous, "browser", "scheduler", "worker")
	if len(ambiguous.SourceCalls()) != 0 {
		t.Fatalf("ambiguous calls %+v", ambiguous.SourceCalls())
	}
}

func TestRunnableComposeParentStaysVisible(t *testing.T) {
	r := markerApps(t, map[string]string{
		"compose.yaml": "services:\n  parent: {build: ./api}\n  secondary: {extends: parent, image: test/worker}\n",
		"api/index.js": `app.get("/orders", list)`,
	})
	checkMarkerNames(t, r, "parent", "secondary")
	if r.RouteLocations["parent"]["GET /orders"] != "api/index.js:1" {
		t.Fatalf("lost parent routes %+v", r.RouteLocations)
	}
}

func TestExternalComposeServiceWithoutLocalDefinition(t *testing.T) {
	r := markerApps(t, map[string]string{
		"compose.yaml": "services:\n  remote: {extends: {file: ../external.yml, service: remote}}\n",
		"package.json": `{"name":"local","scripts":{"start":"node app.js"}}`,
		"app.js":       `app.get("/orders", list)`,
	})
	checkMarkerNames(t, r, "local", "remote")
	if len(r.RouteLocations["remote"]) != 0 {
		t.Fatalf("services %+v routes %+v", r.Services, r.RouteLocations)
	}
}
