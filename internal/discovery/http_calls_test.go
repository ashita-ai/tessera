package discovery_test

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestStaticHTTPCallsMatchServerOperations(t *testing.T) {
	root := t.TempDir()
	write := func(path, content string) { mustWriteFile(t, filepath.Join(root, "services", path), content) }
	write("catalog/server.go", `package catalog
func register(mux *http.ServeMux, path string) {
	mux.HandleFunc("POST "+path, handler)
}
func routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v2/books/{isbn}", handler)
	mux.HandleFunc("GET /v2/books/search", handler)
	mux.HandleFunc("GET /v2/books", handler)
	mux.HandleFunc("DELETE /v2/books/{isbn}", handler)
	mux.HandleFunc("GET /shared", handler)
	mux.HandleFunc("GET /private", handler)
	mux.HandleFunc("POST /upload", handler)
	register(mux, "/v2/books/reserve")
	// mux.HandleFunc("GET /v2/comment", handler)
}
`)
	write("catalog/openapi.yml", `openapi: 3.0.3
info: {title: Catalog}
paths:
  /v2/books/{bookID}:
    get: {}
    delete: {}
`)
	write("library/api.ts", `router.get('/shared', handler)
router.get('/v2/readers/:id', handler)
router.post('/v2/reports', handler)
`)
	write("reporter/api.py", "@app.post('/v2/digests')\ndef publish(): pass\n")
	write("reader/api.ts", `// fetch('/private')
const note = "fetch('/private')"
request<{items: Record<string, Item>}>(token, `+"`/v2/books/${encodeURIComponent(id)}?key=not-in-evidence`"+`)
fetch('/v2/books/search?topic=science')
request(token, "/v2/books/" + id, {method: 'DELETE'})
axios.post('/v2/books/reserve', {method: 'delivery'})
fetch('/shared')
fetch("https://unrelated.example.org/private")
fetch('/private', {method: variableMethod})
fetch('/v2/digests', {method: 'POST'})
fetch('/v2/readers/42')
/* fetch("http://catalog/private") */
fetch(process.env.OUTSIDE_URL + "/v2/books")
fetch("https://catalog.example.org/private")
requestWithRetry((p, init) => request(p, {...init, method: 'POST'}), '/v2/reports')
`)
	write("reader/test/fixture.ts", "fetch('/private')")
	write("reader/another.spec.ts", "fetch('/private')")
	write("client/main.go", `package client
func invoke() {
	http.Get("http://library:9000/shared")
	http.NewRequestWithContext(ctx,http.MethodDelete,fmt.Sprintf("%s/v2/books/%s",base,id),nil)
	c.request(ctx,http.MethodPost,"/v2/books/reserve",nil)
	http.NewRequest(http.MethodPost, endpoint+"/upload",nil)
	http.Get("https://external.example.org/private")
	http.Get(os.Getenv("OUTSIDE_URL") + "/v2/books")
	// http.Get("http://catalog/private")
}
`)
	r, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Specs) != 1 {
		t.Fatalf("source analysis added drafts with synthesis disabled: %+v", r.Specs)
	}
	evidence := map[string]string{}
	for _, d := range r.Dependencies {
		if d.OperationKey == "*" {
			if d.Producer != "library" || d.Consumer != "client" {
				t.Errorf("unexpected wildcard dependency: %+v", d)
			}
			continue
		}
		evidence[d.Consumer+" -> "+d.Producer+" "+d.OperationKey] = d.Evidence
	}
	want := map[string]string{
		"reader -> catalog GET /v2/books/{bookID}":    "services/reader/api.ts:3",
		"reader -> catalog GET /v2/books/search":      "services/reader/api.ts:4",
		"reader -> catalog DELETE /v2/books/{bookID}": "services/reader/api.ts:5",
		"reader -> catalog POST /v2/books/reserve":    "services/reader/api.ts:6",
		"reader -> reporter POST /v2/digests":         "services/reader/api.ts:10",
		"reader -> library GET /v2/readers/{id}":      "services/reader/api.ts:11",
		"reader -> library POST /v2/reports":          "services/reader/api.ts:15",
		"client -> library GET /shared":               "services/client/main.go:3",
		"client -> catalog DELETE /v2/books/{bookID}": "services/client/main.go:4",
		"client -> catalog POST /v2/books/reserve":    "services/client/main.go:5",
	}
	if !reflect.DeepEqual(evidence, want) {
		t.Fatalf("wrong static operations:\n got %v\nwant %v", evidence, want)
	}
	for svc, routes := range map[string]map[string]string{
		"catalog":  {"GET /v2/books/{isbn}": "services/catalog/server.go:6", "POST /v2/books/reserve": "services/catalog/server.go:13"},
		"reporter": {"POST /v2/digests": "services/reporter/api.py:1"},
		"library":  {"GET /v2/readers/{id}": "services/library/api.ts:2"},
	} {
		for key, want := range routes {
			if got := r.RouteLocations[svc][key]; got != want {
				t.Errorf("expected %s %s in %s, got %s", svc, key, want, got)
			}
		}
	}
	out, _ := json.Marshal(r.ToScanResponse(false, nil))
	if strings.Contains(string(out), "not-in-evidence") || strings.Contains(string(out), "GET /v2/comment") {
		t.Fatalf("leaked request details or commented routes: %s", out)
	}
}

func TestImportedCallsIdentifyAffectedConsumers(t *testing.T) {
	const base = `openapi: 3.0.3
info: {title: Products, version: "1"}
paths:
  /v2/products:
    get: {responses: {"200": {description: ok}}}
`
	const operation = "  /v2/products/{sku}:\n    get: {responses: {\"200\": {description: ok}}}\n"
	root := t.TempDir()
	write := func(path, content string) { mustWriteFile(t, filepath.Join(root, "services", path), content) }
	write("inventory/api.yml", base+operation)
	write("catalog/client.ts", "fetch('/v2/products')")
	write("checkout/client.go", `package checkout
func lookup(sku string) {
	http.NewRequest("GET", baseURL + "/v2/products/" + sku, nil)
}`)
	st, coord, syncer, _ := setupDiscoveryTest(t)
	ctx := t.Context()
	scan, err := syncer.ScanAndImportDir(ctx, root, "", true)
	if err != nil || scan.Report.ContractsPublished != 1 || len(scan.Dependencies) != 2 {
		t.Fatalf("unexpected scan %+v, err=%v", scan, err)
	}
	producer, err := st.GetServiceByName(ctx, "inventory", "production")
	if err != nil {
		t.Fatal(err)
	}
	check, err := coord.Check(ctx, coordinator.PublishInput{
		ServiceID: producer.ID,
		Interfaces: []coordinator.InterfaceSubmission{{
			InterfaceName: scan.Specs[0].InterfaceName,
			Protocol:      domain.ProtocolOpenAPI, RawSpec: base,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !check.RequiresProposal || len(check.AffectedServices) != 1 || check.AffectedServices[0].ServiceName != "checkout" {
		t.Fatalf("expected only the detail lookup caller, got %+v", check)
	}
	steps := check.AffectedServices[0].MigrationSteps
	if len(steps) != 1 || steps[0].NeedsUsageCheck || steps[0].CallSite != "services/checkout/client.go:3" {
		t.Fatalf("missing source context in check: %+v", steps)
	}
}

func TestStaticHTTPInferencePreservesWildcardAndAvoidsGuessing(t *testing.T) {
	root := t.TempDir()
	write := func(path, content string) { mustWriteFile(t, filepath.Join(root, "services", path), content) }
	for _, name := range []string{"pricing", "pricing-api"} {
		write(name+"/routes.ts", "app.get('/v1/prices/:id', handler)")
	}
	write("billing/client.ts", "fetch(`${process.env.PRICING_URL}/v1/prices/${id}`)\nfetch(process.env.PRICING_URL + dynamicPath)")
	write("unresolved/client.ts", "fetch('/v1/prices/5')")
	write("console/client.ts", "fetch(`${process.env.REMOTE_URL}/v1/prices/5`)")
	r, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range r.Dependencies {
		got = append(got, d.Consumer+" -> "+d.Producer+" "+d.OperationKey)
	}
	want := []string{"billing -> pricing GET /v1/prices/{id}"}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected evidence: %v", got)
	}
}

func TestClientSnapshotClassificationAndImport(t *testing.T) {
	const base = `openapi: 3.0.3
info: { title: Inventory, version: "1" }
servers:
  - url: https://warehouse.example.org
paths:
  /v2/items:
    get: { responses: { "200": { description: ok } } }
`
	const canonical = base + "  /v2/warehouse:\n    get: {}\n"
	const copy = base + "  /v2/old:\n    post: {}\n"
	for _, tc := range []struct {
		name                               string
		producer, client                   string
		declared, exposes, noCall, invalid bool
		wantCopy                           bool
	}{
		{name: "client snapshot", producer: canonical, client: copy, wantCopy: true},
		{name: "invalid producer still fails", producer: canonical + "  /v2/warehouse:\n    get: {}\n", client: copy, invalid: true, wantCopy: true},
		{name: "invalid client stays visible", producer: canonical, client: copy + "  /v2/old:\n    post: {}\n", invalid: true},
		{name: "explicit ownership", producer: canonical, client: copy, declared: true},
		{name: "two implementations", producer: canonical, client: copy, exposes: true},
		{name: "no consumer evidence", producer: canonical, client: copy, noCall: true},
		{name: "different identity", producer: canonical, client: strings.Replace(copy, "Inventory", "Unrelated", 1)},
		{name: "different host", producer: canonical, client: strings.Replace(copy, "warehouse.example.org", "remote.example.org", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(path, content string) { mustWriteFile(t, filepath.Join(root, "services", path), content) }
			write("warehouse/api.yaml", tc.producer)
			write("warehouse/service.ts", "router.get('/v2/items', handler)")
			write("tool/api.yaml", tc.client)
			if !tc.noCall {
				write("tool/client.ts", "request<Lookup>(token, '/v2/items')")
			}
			if tc.declared {
				write("tool/tessera.yaml", "service: tool\ninterfaces:\n  - spec: api.yaml\n")
			}
			if tc.exposes {
				write("tool/service.ts", "app.get('/v2/items', handler)")
			}
			st, _, syncer, _ := setupDiscoveryTest(t)
			scan, err := syncer.ScanAndImportDir(t.Context(), root, "", true)
			if err != nil {
				t.Fatal(err)
			}
			if tc.invalid != (len(scan.Report.Errors) > 0) {
				t.Fatalf("validation errors: %v", scan.Report.Errors)
			}
			if !tc.wantCopy {
				if len(scan.ClientSnapshots) != 0 || len(scan.Specs) != 2 {
					t.Fatalf("false snapshot: %+v", scan)
				}
				return
			}
			expect := domain.ClientSnapshot{MatchedOperations: 1, Consumer: "tool", Producer: "warehouse", RelPath: "services/tool/api.yaml", ProducerPath: "services/warehouse/api.yaml", MissingOperations: []string{"GET /v2/warehouse"}, ExtraOperations: []string{"POST /v2/old"}}
			wantSpecs := 1
			if tc.invalid {
				// Invalid explicit OpenAPI spec stays visible while inferred-http fallback is synthesized from source routes.
				wantSpecs = 2
			}
			if !reflect.DeepEqual(scan.ClientSnapshots, []domain.ClientSnapshot{expect}) || len(scan.Specs) != wantSpecs {
				t.Fatalf("snapshot assignment: %+v, specs=%+v", scan.ClientSnapshots, scan.Specs)
			}
			for _, sp := range scan.Specs {
				if sp.ServiceName != "warehouse" {
					t.Fatalf("unexpected spec owner: %+v", scan.Specs)
				}
			}
			// Both valid explicit spec and degraded inferred-http fallback publish 1 working contract.
			if scan.Report.ContractsPublished != 1 {
				t.Fatalf("incorrectly published: %+v", scan.Report)
			}
			svc, err := st.GetServiceByName(t.Context(), "tool", "production")
			if err != nil {
				t.Fatal(err)
			}
			ifaces, err := st.ListInterfacesByService(t.Context(), svc.ID)
			if err != nil || len(ifaces) > 0 {
				t.Fatalf("client became a producer: %+v %v", ifaces, err)
			}
			deps, err := st.ListDependencies(t.Context(), svc.ID, "")
			if err != nil || len(deps) != 1 || deps[0].OperationKey != "GET /v2/items" {
				t.Fatalf("expected operation-level dependency without redundant wildcard: %+v %v", deps, err)
			}
		})
	}
}
