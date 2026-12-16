package cli

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func impactReply(t *testing.T, r localReply) localreview.ImpactReport {
	t.Helper()
	var report localreview.ImpactReport
	if r.Result.Failed || json.Unmarshal(r.Result.Structured, &report) != nil || report.NextAction == "" || report.Results == nil {
		t.Fatalf("invalid reply %+v", r.Result.Content)
	}
	return report
}
func TestImpactConflictFromEitherSide(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/routes.go", `package catalog
func register(){
 mux.HandleFunc("GET /books/{id}", find)
 mux.HandleFunc("DELETE /books/{id}", remove)
}`)
	p.write("services/catalog/book.go", `package catalog
func find() {}
func remove() {
    pending()
}
func helper() {}
`)
	p.write("services/client/a.ts", `fetch("/books/42")
fetch("/books/42?token=hidden-token",{method:"DELETE"})`)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.save()
	duplicate := strings.Replace(callerSpec, "    delete: {}", "    delete: {responses: {204: {}, 503: {description: hidden-message}}}", 1) + "  /books/{id}:\n    delete: {responses: {204: {}}}\n"
	p.write("services/catalog/openapi.yaml", duplicate)
	head := p.save()
	p.write("services/catalog/openapi.yaml", callerSpec)
	calls := []string{
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/book.go","line":4}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/openapi.yaml","line":10}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/client/a.ts","line":2}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/routes.go","line":4}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/book.go","line":6}}`,
	}
	got := localSession(t, p.dir, calls, "--head", head)
	for i, kind := range []string{"handler", "contract", "caller", "registration"} {
		r := impactReply(t, got[i])
		if r.Status != "conflict" || r.Commit != head || r.Total != 1 || strings.Contains(string(got[i].Result.Structured), "hidden-") {
			t.Fatalf("call %d: %s", i, got[i].Result.Structured)
		}
		h := r.Results[0]
		if h.Operation != "DELETE /books/{id}" || !slices.Equal(h.MatchedBy, []string{kind}) || len(h.Registrations) != 1 || h.Registrations[0].Handler.Name != "remove" || h.Watch != nil || len(h.Calls) != 1 || h.Calls[0].Location != "services/client/a.ts:2" || len(h.Specs) != 1 || h.Specs[0].Valid {
			t.Fatalf("%+v", h)
		}
		sites := h.Specs[0].Declarations
		if len(sites) != 2 || sites[0].PathLine != 4 || sites[1].PathLine != 9 || !slices.Equal(sites[0].Responses, []string{"204", "503"}) || !slices.Equal(sites[1].Responses, []string{"204"}) {
			t.Fatalf("lost declarations %+v", sites)
		}
	}
	if miss := impactReply(t, got[4]); miss.Status != "unresolved" || miss.Total != 0 {
		t.Fatalf("assigned nearby handler: %+v", miss)
	}
	working := impactReply(t, localSession(t, p.dir, calls[:1])[0])
	if working.Scope != "working_tree" || working.Status != "located" || working.Total != 1 || working.Results[0].Contract != "matched" || working.Results[0].Watch == nil {
		t.Fatalf("working: %+v", working)
	}
}

func TestImpactPaginationAndSafeInputs(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/server.go", `package catalog
func register(){
 mux.HandleFunc("GET /books/{id}", common)
 mux.HandleFunc("GET /bookmarks", common)
}
func common(){
 list()
}`)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.write("services/aaa/a.ts", strings.Repeat("fetch('/books/42')\n", 7))
	p.write("services/zzz/z.ts", "fetch('/books/12')")
	p.save()
	calls := []string{
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/server.go","line":7,"limit":1}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/server.go","limit":1,"offset":1}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/aaa/a.ts","line":7}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/openapi.yaml","line":5}}`,
	}
	for _, args := range []string{`{}`, `{"file":"x","line":0}`, `{"file":"x","line":1.5}`, `{"file":"../file.go"}`, `{"file":"/tmp/x"}`, `{"file":".git/config"}`, `{"file":"https://example.org"}`, `{"file":"x","head":"HEAD"}`} {
		calls = append(calls, fmt.Sprintf(`{"name":"tessera_impact","arguments":%s}`, args))
	}
	got := localSession(t, p.dir, calls)
	first, second := impactReply(t, got[0]), impactReply(t, got[1])
	if first.Total != 2 || first.NextOffset != 1 || len(first.Results) != 1 || second.Total != 2 || second.NextOffset != 0 || second.Results[0].Operation != "GET /bookmarks" {
		t.Fatalf("%+v %+v", first, second)
	}
	for _, i := range []int{0, 2, 3} {
		h := impactReply(t, got[i]).Results[0]
		if h.Operation != "GET /books/{id}" || len(h.Calls) != 5 || h.Omitted != 3 || h.Calls[1].Consumer != "zzz" || i == 2 && h.Calls[0].Location != "services/aaa/a.ts:7" {
			t.Fatalf("lost caller %d: %+v", i, h)
		}
	}
	args, _ := json.Marshal(first.Results[0].Watch)
	watch := watchReply(t, localSession(t, p.dir, []string{fmt.Sprintf(`{"name":"tessera_watch","arguments":%s}`, args)})[0])
	if watch.Target.Omitted != 3 || watch.Target.Calls[1].Consumer != "zzz" {
		t.Fatal(watch.Target)
	}
	for i, r := range got[4:] {
		if !r.Result.Failed {
			t.Errorf("accepted %s", calls[i+4])
		}
	}
}

func TestImpactRefreshAndAmbiguousContracts(t *testing.T) {
	p := rangeFixture{t, t.TempDir()}
	p.write("services/catalog/one.yaml", callerSpec)
	project := localreview.NewExploreProject(p.dir, "HEAD", "", nil)
	read := func() *localreview.ImpactHit {
		t.Helper()
		v, err := project.Impact(t.Context(), "services/catalog/one.yaml", 5, 5, 0)
		if err != nil {
			t.Fatal(err)
		}
		return v.(localreview.ImpactReport).Results[0]
	}
	if h := read(); h.Contract != "spec_only" || h.Watch == nil {
		t.Fatal(h)
	}
	p.write("services/catalog/two.yaml", callerSpec)
	if h := read(); h.Contract != "ambiguous" || len(h.Specs) != 2 || h.Watch != nil {
		t.Fatal(h)
	}
}

func TestImpactInvalidContractParameterNames(t *testing.T) {
	p := rangeFixture{t, t.TempDir()}
	p.write("services/catalog/server.go", `package catalog
func register(){
 mux.HandleFunc("GET /books/{book}",find)
 mux.HandleFunc("GET /other/books/{book}",other)
}`)
	p.write("services/catalog/openapi.yaml", callerSpec+"  /books/{id}:\n    get: {}\n")
	p.write("services/reader/a.ts", "fetch('/books/4')")
	run := func(line int) *localreview.ImpactHit {
		t.Helper()
		res, err := localreview.NewExploreProject(p.dir, "HEAD", "", nil).Impact(t.Context(), "services/catalog/server.go", line, 5, 0)
		if err != nil {
			t.Fatal(err)
		}
		r := res.(localreview.ImpactReport)
		if r.Total != 1 {
			t.Fatal(r)
		}
		return r.Results[0]
	}
	if h := run(3); h.Contract != "conflict" || h.Watch != nil || len(h.Calls) != 1 || len(h.Specs) != 1 {
		t.Fatal(h)
	}
	if h := run(4); h.Contract != "source_only" || len(h.Calls) > 0 || len(h.Specs) > 0 {
		t.Fatal(h)
	}
	p.write("services/catalog/other.yaml", strings.ReplaceAll(callerSpec, "{id}", "{isbn}"))
	if h := run(3); h.Watch != nil || h.Contract != "ambiguous" {
		t.Fatal(h)
	}
}

func TestImpactPhysicalDeclarations(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yml", `services:
  orders:
    build: ./services/orders
  catalog:
    build: ./services/catalog
  reader:
    build: ./services/reader
`)
	p.write("services/catalog/graph.graphql", `type Query {
  product(
    id: ID!
  ): Product
  products: [Product!]!
}
type Product { id: ID! }
`)
	p.write("protos/services.proto", `syntax = "proto3";
package bookshop;
message Shared { string id = 1; }
service Orders {
  rpc Lookup(Shared) returns (Shared);
}

// Two providers share a physical file and a method name.
service Catalog {
  rpc Lookup(Shared)
    returns (Shared);
}
`)
	p.write("services/reader/caller.go", `package reader
func lookup(){
 pb.NewCatalogClient(conn).Lookup(ctx,query)
}`)
	p.save()
	p.write("services/reader/other.go", "package reader")
	head := p.save()
	// Move every line in the mutable file. A pinned query must read the original.
	p.write("protos/services.proto", "// edited")
	got := localSession(t, p.dir, []string{
		`{"name":"tessera_impact","arguments":{"file":"protos/services.proto","line":11}}`,
		`{"name":"tessera_impact","arguments":{"file":"protos/services.proto","line":5}}`,
		`{"name":"tessera_impact","arguments":{"file":"protos/services.proto","line":3}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/reader/caller.go","line":3}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/graph.graphql","line":3}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/graph.graphql","line":7}}`,
	}, "--head", head)
	for _, tc := range []struct {
		index             int
		op                string
		start, end, calls int
	}{
		{0, "bookshop.Catalog/Lookup", 10, 11, 1}, {1, "bookshop.Orders/Lookup", 5, 5, 0},
		{3, "bookshop.Catalog/Lookup", 10, 11, 1}, {4, "Query.product", 2, 4, 0},
	} {
		r := impactReply(t, got[tc.index])
		if r.Status != "located" || r.Total != 1 || r.Commit != head {
			t.Fatalf("%d: %s", tc.index, got[tc.index].Result.Structured)
		}
		h := r.Results[0]
		if h.Operation != tc.op || len(h.Specs) != 1 || h.Watch == nil || h.Specs[0].Definition == nil || *h.Specs[0].Definition != (localreview.OperationRange{Start: tc.start, End: tc.end}) || len(h.Calls) != tc.calls {
			t.Fatalf("%d: %s", tc.index, got[tc.index].Result.Structured)
		}
	}
	shared := impactReply(t, got[2])
	if shared.Status != "located" || shared.Total != 2 || shared.Commit != head {
		t.Fatalf("shared proto message: %s", got[2].Result.Structured)
	}
	if shared.Results[0].Operation != "bookshop.Catalog/Lookup" || len(shared.Results[0].Calls) != 1 ||
		shared.Results[1].Operation != "bookshop.Orders/Lookup" || len(shared.Results[1].Calls) != 0 {
		t.Fatalf("shared proto message results: %s", got[2].Result.Structured)
	}
	for _, h := range shared.Results {
		if !slices.Equal(h.MatchedBy, []string{"contract_type"}) || len(h.Specs) != 1 || h.Specs[0].Definition == nil || *h.Specs[0].Definition != (localreview.OperationRange{Start: 3, End: 3}) {
			t.Fatalf("shared proto message definition: %s", got[2].Result.Structured)
		}
	}
	if report := impactReply(t, got[5]); report.Status != "unresolved" {
		t.Fatalf("claimed shared GraphQL type: %s", got[5].Result.Structured)
	}
}
