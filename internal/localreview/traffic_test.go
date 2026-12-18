package localreview

import (
	"encoding/json"
	"fmt"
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

func TestTrafficErrorLocations(t *testing.T) {
	source := CheckoutContext{}
	var rows []mcp.TrafficRow
	for i := 1; i <= mcp.MaxPreflightLocations+2; i++ {
		op := fmt.Sprintf("GET /books/%d", i)
		source.Results = append(source.Results, ContextHit{Producer: "books", Operation: op, Registration: fmt.Sprintf("main.go:%d", i)})
		rows = append(rows, mcp.TrafficRow{Route: op, Status: 503, Count: 1})
	}
	source.Results = append(source.Results,
		ContextHit{Producer: "books", Operation: "POST /books", Registration: "main.go:2"},
		ContextHit{Producer: "books", Operation: "GET /duplicate", Registration: "main.go:3"},
		ContextHit{Producer: "users", Operation: "GET /duplicate", Registration: "other.go:4"},
		ContextHit{Producer: "users", Operation: "GET /unsafe", Registration: "../bad.go:3"})
	rows = append(rows,
		mcp.TrafficRow{Route: "POST /books", Status: 500, Count: 5},
		mcp.TrafficRow{Route: "GET /books/3", Status: 502, Count: 4},
		mcp.TrafficRow{Route: "GET /books/1", Status: 429, Count: 100},
		mcp.TrafficRow{Route: "GET /duplicate", Status: 502, Count: 9},
		mcp.TrafficRow{Route: "GET /unsafe", Status: 500, Count: 2},
		mcp.TrafficRow{Route: "GET /missing", Status: 500, Count: 1},
		mcp.TrafficRow{Status: 503, Count: 2})
	got := matchTraffic(source, rows).ServerErrors
	if got == nil || got.Records != mcp.MaxPreflightLocations+25 || got.Unlocated != 14 || got.Omitted != 2 || got.Preflight == nil {
		t.Fatalf("%+v", got)
	}
	sites := got.Preflight.Locations
	if len(sites) != mcp.MaxPreflightLocations || sites[0].Line != 2 || sites[1].Line != 3 || sites[2].Line != 1 || sites[3].Line != 4 {
		t.Fatalf("unexpected sites %+v", sites)
	}
	if _, err := preflightQueries(mcp.PreflightRequest{Locations: sites}); err != nil {
		t.Fatal(err)
	}
	only := matchTraffic(source, rows[len(rows)-4:]).ServerErrors
	if only == nil || only.Preflight != nil || only.Unlocated != 14 {
		t.Fatalf("offered unresolved coordinates %+v", only)
	}
	if matchTraffic(source, []mcp.TrafficRow{{Route: "GET /books/2", Status: 404, Count: 3}}).ServerErrors != nil {
		t.Fatal("4xx counted as server errors")
	}
}

func TestTrafficBatchWidth(t *testing.T) {
	var source CheckoutContext
	for i := range 13 {
		hit := ContextHit{Producer: "example", Operation: fmt.Sprintf("GET /media/%d", i), Registration: "main.go:4"}
		source.Results = append(source.Results, hit, hit)
	}
	source.Results = append(source.Results, ContextHit{Producer: "example", Operation: "POST /media", Registration: "main.go:7"})
	for op, limit := range map[string]int{"GET /media/9": 10, "POST /media": 1} {
		report := matchTraffic(source, []mcp.TrafficRow{{Route: op, Status: 503, Count: 1}})
		if got := report.ServerErrors.Preflight.Limit; got != limit {
			t.Fatalf("%s: width %d, want %d", op, got, limit)
		}
	}
}
