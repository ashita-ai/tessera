package discovery_test

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/discovery"
)

func TestRepositoryKubernetesFixtureIsolation(t *testing.T) {
	const web = `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  template:
    spec:
      containers:
      - name: web
        env: [{name: CATALOG_URL, value: "http://catalog"}]
        readinessProbe: {httpGet: {path: /ready, port: 80}}
`
	tree := fstest.MapFS{
		"pkg/testdata/example/web.yaml": {Data: []byte(web)},
		"ui/__tests__/api.yml":          {Data: []byte(repoService)},
		"tests/fixtures/db.yaml":        {Data: []byte(repoWorkload)},
		"deploy/test/web.yaml":          {Data: []byte("apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web}")},
		"fixtures/tessera.yaml":         {Data: []byte("service: catalog\ninterfaces: [{spec: schema.yaml}]")},
		"fixtures/schema.yaml":          {Data: []byte("openapi: 3.0.3\ninfo: {title: books, version: '1'}\npaths: {}")},
	}
	root := t.TempDir()
	result, err := discovery.AutoDetectFS(root, tree, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	checkMarkerNames(t, result, "catalog", "web")
	if len(result.Specs) != 1 || result.Specs[0].ServiceName != "catalog" || len(result.Dependencies) != 0 {
		t.Fatalf("contracts=%+v dependencies=%+v", result.Specs, result.Dependencies)
	}
	index := discovery.NewRouteIndex(&discovery.AutoDetectResult{
		RouteLocations: map[string]map[string]string{"web": {"GET /ready": "routes.go:1"}},
	})
	removed, err := index.MissingFromFS(root, tree)
	if err != nil || len(removed) != 1 || len(removed[0].Probes) != 0 {
		t.Fatalf("fixture influenced route review: %+v, %v", removed, err)
	}
	// The same file should produce evidence when explicitly scanning
	// a checkout rooted at testdata.
	tree["pkg/testdata/catalog.yaml"] = &fstest.MapFile{Data: []byte("apiVersion: v1\nkind: Service\nmetadata: {name: catalog}")}
	sub, err := fs.Sub(tree, "pkg/testdata")
	if err != nil {
		t.Fatal(err)
	}
	direct, err := discovery.AutoDetectFS(root, sub, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	checkMarkerNames(t, direct, "catalog", "web")
	if len(direct.Dependencies) != 1 || direct.Dependencies[0].Consumer != "web" || direct.Dependencies[0].Producer != "catalog" {
		t.Fatalf("missing direct scan dependency: %+v", direct.Dependencies)
	}
}

func TestRepositoryKubernetesManifestNames(t *testing.T) {
	result := markerApps(t, map[string]string{
		"deploy/resources.yml": strings.Join([]string{
			strings.Replace(repoWorkload, "name: stock", "name: PROJECT-stock, labels: {app: stock}", 1),
			strings.Replace(repoService, "shop-public", "SHOP-public", 1),
			strings.Replace(repoService, "shop-public", "shop.private", 1),
			strings.Replace(repoWorkload, "namespace: retail", "namespace: '${NAMESPACE}'", 1),
			strings.Replace(repoWorkload, "name: stock", "name: stock.v2", 1),
			repoService,
		}, "\n---\n"),
	})
	checkMarkerNames(t, result, "stock.v2")
	if aliases := result.Services[0].ServiceAliases; len(aliases) != 1 || aliases[0] != "shop-public" {
		t.Fatalf("expected a single resolved selector, got %v", aliases)
	}
}

func TestRepositoryKubernetesKustomizePatches(t *testing.T) {
	const overlay = `apiVersion: kustomize.config.k8s.io/v1alpha1
kind: Component
resources: [./shared.yaml]
patches:
  - path: ./before.yaml
    target: {kind: Service}
  - path: shared.yaml
  - path: ../elsewhere/before.yaml
patchesStrategicMerge: [worker.yaml]
`
	const patch = "apiVersion: v1\nkind: Service\nmetadata: {name: placeholder}\nspec: {type: ClusterIP}"
	for _, filename := range []string{"kustomization.yaml", "kustomization.yml", "Kustomization"} {
		t.Run(filename, func(t *testing.T) {
			result := markerApps(t, map[string]string{
				"overlay/" + filename:     overlay,
				"overlay/before.yaml":     patch,
				"overlay/worker.yaml":     repoWorkload,
				"overlay/shared.yaml":     repoService,
				"elsewhere/before.yaml":   strings.Replace(repoService, "shop-public", "standalone", 1),
				"elsewhere/settings.yaml": overlay,
			})
			checkMarkerNames(t, result, "shop-public", "standalone")
		})
	}
}
