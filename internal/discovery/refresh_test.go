package discovery_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestIndependentScansRetireOnlyTheirOwnInferences(t *testing.T) {
	st, _, syncer, _ := setupDiscoveryTest(t)
	ctx := t.Context()
	dir := t.TempDir()
	compose := filepath.Join(dir, "docker-compose.yml")
	const chart = `kind: Deployment
metadata: {name: client}
spec:
  template:
    spec:
      containers:
      - env: [{name: SERVER_HOST, value: gateway}]
---
kind: Deployment
metadata: {name: blue}
spec: {template: {metadata: {labels: {release: old}}}}
---
kind: Deployment
metadata: {name: green}
spec: {template: {metadata: {labels: {release: new}}}}
---
kind: Service
metadata: {name: gateway}
spec: {selector: {release: old}}
`
	check := func(names ...string) {
		t.Helper()
		edges, err := st.ListAllDependencies(ctx)
		if err != nil || len(edges) != len(names) {
			t.Fatalf("wanted %v, saw %v (%v)", names, edges, err)
		}
		for _, name := range names {
			svc, err := st.GetServiceByName(ctx, name, "production")
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, edge := range edges {
				if edge.ProducerServiceID == svc.ID && edge.Source == domain.SourceStatic {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing %s from %+v", name, edges)
			}
		}
	}
	load := func(raw string) {
		t.Helper()
		graph, err := discovery.ParseKubernetesManifests([]byte(raw), "shop")
		if err != nil {
			t.Fatal(err)
		}
		if report, err := discovery.ImportInfrastructure(ctx, st, graph); err != nil || len(report.Errors) != 0 {
			t.Fatalf("import %v (%v)", report, err)
		}
	}
	scan := func() {
		t.Helper()
		if _, err := syncer.ScanAndImportDir(ctx, dir, "", true); err != nil {
			t.Fatal(err)
		}
	}
	load(chart)
	check("blue")
	mustWriteFile(t, compose, "services:\n  client:\n    image: client\n    depends_on: [blue]\n  blue:\n    image: api\n")
	scan()
	check("blue")
	load(strings.Replace(chart, "selector: {release: old}", "selector: {release: new}", 1))
	check("blue", "green")
	if err := os.WriteFile(compose, []byte("services:\n  client:\n    image: client\n  blue:\n    image: api\n"), 0600); err != nil {
		t.Fatal(err)
	}
	scan()
	check("green")
	load("kind: List\nitems: []")
	check()
}
