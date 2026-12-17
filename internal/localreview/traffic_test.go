package localreview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestTrafficAccounting(t *testing.T) {
	book := ContextHit{Producer: "catalog", Operation: "GET /books/{id}", Route: "GET /books/{key}", Registration: "a.go:5", Handler: "book", SpecPath: "a.yaml"}
	other := book
	other.Producer, other.Registration = "library", "b.go:7"
	source := CheckoutContext{Scope: "commit", Commit: "fixed", Results: []ContextHit{book, book, other, {Producer: "catalog", Operation: "GET /other", SpecPath: "a.yaml"}}}
	rows := []mcp.TrafficRow{
		{Service: "catalog", Route: "GET /books/{key}", Status: 200, Count: 4},
		{Service: "catalog", Route: "GET /books/{key}", Status: 404, Count: 3},
		{Service: "catalog", Route: "GET /books/{key}", Status: 200, Count: 1},
		{Service: "catalog", Route: "GET /books/{book}", Status: 500, Count: 10},
		{Route: "GET /books/{id}", Status: 200, Count: 9},
		{Route: "POST /books/{key}", Status: 201, Count: 5},
		{Route: "GET /books/private-value", Status: 409, Count: 1},
		{Route: "GET /other", Status: 200, Count: 7},
		{Status: 401, Count: 12},
	}
	got := matchTraffic(source, rows)
	if got.Records != 52 || got.Matched != 18 || got.Unmatched != 13 || got.Ambiguous != 9 || got.WithoutRoute != 12 || len(got.Results) != 7 || got.Commit != "fixed" {
		t.Fatalf("%+v", got)
	}
	hit := got.Results[0]
	if hit.Match != "exact" || hit.Operation != book.Operation || hit.SpecPath != "a.yaml" || hit.Handler != "book" || len(hit.Rows) != 3 || hit.StatusCounts[200] != 5 || hit.StatusCounts[404] != 3 {
		t.Fatal(hit)
	}
	if got.Results[1].Match != "parameter_shape" || got.Results[2].Candidates != 2 || got.Results[2].Operation != "" || got.Results[2].Producer != "" {
		t.Fatal(got.Results)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "private-value") {
		t.Fatal("unmatched input reflected in report")
	}
}

func TestTrafficFreshWorkingTree(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("svc/routes.ts", `router.get('/books', list)`)
	p := &Project{dir: f.dir, sourceOnly: true}
	rows := []mcp.TrafficRow{{Route: "GET /books", Status: 404, Count: 1}}
	check := func(n int64) {
		got, err := p.Traffic(t.Context(), rows, false)
		if err != nil || got.(TrafficReport).Matched != n || p.pinnedContext != nil {
			t.Fatal(got, err)
		}
	}
	check(1)
	f.write("svc/routes.ts", `router.post('/books', store)`)
	check(0)
}
