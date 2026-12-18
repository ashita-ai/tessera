package localreview

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestCompareTrafficPairing(t *testing.T) {
	const book = "GET /books/{id}"
	source := CheckoutContext{Scope: "commit", Commit: "head", Results: []ContextHit{
		{Producer: "shop", Operation: book, Registration: "book.go:2"},
		{Producer: "library", Operation: book, Registration: "book.go:3"},
		{Producer: "shop", Operation: "GET /books", Registration: "book.go:4"},
	}}
	before := []mcp.TrafficRow{
		{Service: "shop", Route: book, Status: 503, Count: 2},
		{Service: "shop", Route: book, Status: 503, Count: 5},
		{Service: "shop", Route: "GET /books", Status: 200, Count: 21},
		{Service: "library", Route: book, Status: 500, Count: 11},
		{Status: 500, Count: 1},
		{Route: book, Status: 504, Count: 1},
		{Route: "GET /unlisted/private-value", Status: 502, Count: 1},
	}
	after := []mcp.TrafficRow{
		{Service: "shop", Route: book, Status: 400, Count: 10},
		{Service: "shop", Route: book, Status: 500, Count: 1},
		{Service: "shop", Route: "GET /books", Status: 200, Count: 21},
		// A differently labeled template may resolve to the same location.
		{Service: "library", Route: "GET /books/{key}", Status: 503, Count: 9},
		{Status: 500, Count: 2},
		{Route: book, Status: 502, Count: 2},
		{Route: "GET /unlisted/private-value", Status: 502, Count: 2},
	}
	rows := slices.Concat(before, after)
	report := compareTraffic(matchTraffic(source, rows), rows, len(before))
	previous := TrafficTotals{
		WithoutStaticCaller: 39, ServerErrorsWithoutCaller: 18,
		ResponseCoverage: ResponseCoverage{"2xx": {Records: 21}, "5xx": {Records: 21}},
		Records:          42, Matched: 39, ServerErrors: 21,
		Ambiguous: 1, Unmatched: 1, WithoutRoute: 1, Unlocated: 3,
	}
	current := TrafficTotals{
		WithoutStaticCaller: 41, ServerErrorsWithoutCaller: 10,
		ResponseCoverage: ResponseCoverage{"2xx": {Records: 21}, "4xx": {Records: 10}, "5xx": {Records: 16}},
		Records:          47, Matched: 41, ServerErrors: 16, ClientErrors: 10,
		Ambiguous: 2, Unmatched: 2, WithoutRoute: 2, Unlocated: 6,
	}
	if report.Total != 7 || report.Paired != 5 ||
		!reflect.DeepEqual(report.Previous, previous) || !reflect.DeepEqual(report.Current, current) {
		t.Fatalf("%+v", report)
	}
	if report.Results[0].Presence != "previous_only" || report.Results[1].Presence != "current_only" || report.Results[1].Match != "parameter_shape" {
		t.Fatal(report.Results)
	}
	for _, v := range report.Results {
		if v.Producer == "shop" && v.Operation == book {
			if !slices.Equal(v.PreviousRows, []int{0, 1}) || !slices.Equal(v.CurrentRows, []int{0, 1}) || v.Previous[503] != 7 || v.Current[500] != 1 || v.ServerDelta == nil || *v.ServerDelta != -6 || v.ClientDelta == nil || *v.ClientDelta != 10 {
				t.Fatal(v)
			}
		} else if v.ServerDelta != nil || v.ClientDelta != nil {
			t.Fatal("unexpected error comparison", v)
		}
	}
	raw, err := json.Marshal(report)
	if err != nil || strings.Contains(string(raw), "private-value") {
		t.Fatal("unmatched input reflected", err)
	}
}

func TestCompareTrafficSnapshotPages(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("svc/routes.ts", `router.get('/books', list)
router.post('/books', create)
router.get('/authors', authors)`)
	p := &Project{dir: f.dir, sourceOnly: true}
	rows := []mcp.TrafficRow{{Route: "GET /books", Status: 500, Count: 3}, {Route: "POST /books", Status: 502, Count: 3}, {Route: "GET /authors", Status: 200, Count: 12}}
	run := func(req mcp.TrafficComparisonRequest) TrafficComparison {
		t.Helper()
		got, err := p.CompareTraffic(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return got.(TrafficComparison)
	}
	req := mcp.TrafficComparisonRequest{Previous: rows, Current: rows, Limit: 1, Query: "books"}
	a := run(req)
	if a.Total != 3 || a.Matched != 2 || len(a.Results) != 1 || a.Results[0].Operation != "GET /books" || a.Next["traffic_id"] != a.ID || a.Next["offset"] != 1 || a.Next["query"] != "books" || a.Next["traffic"] != nil {
		t.Fatal(a)
	}
	f.write("svc/routes.ts", `router.get('/authors', authors)`)
	page := mcp.TrafficComparisonRequest{ID: a.ID, Offset: 1, Query: "books", Limit: 1}
	b := run(page)
	if b.ID != a.ID || b.Matched != 2 || len(b.Results) != 1 || b.Results[0].Operation != "POST /books" || b.Next != nil {
		t.Fatal(b)
	}
	fresh := run(req)
	if fresh.ID == a.ID || fresh.Matched != 0 || fresh.Previous.Unmatched != 6 || fresh.Next != nil {
		t.Fatal(fresh)
	}
	if _, err := p.CompareTraffic(t.Context(), page); err == nil {
		t.Fatal("reused expired comparison")
	}
}

func FuzzTrafficAccounting(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7}, uint8(3))
	f.Fuzz(func(t *testing.T, raw []byte, s uint8) {
		if len(raw) < 2 || len(raw) > 100 {
			return
		}
		var rows []mcp.TrafficRow
		var total int64
		for _, v := range raw {
			row := mcp.TrafficRow{Route: fmt.Sprintf("GET /%d", v%6), Status: 400 + int(v)%200, Count: int64(v) + 1}
			rows = append(rows, row)
			total += row.Count
		}
		split := 1 + int(s)%(len(rows)-1)
		r := compareTraffic(matchTraffic(CheckoutContext{}, rows), rows, split)
		if r.Previous.Records+r.Current.Records != total {
			t.Fatal("lost records")
		}
		for _, tot := range []TrafficTotals{r.Previous, r.Current} {
			if tot.ClientErrors+tot.ServerErrors != tot.Records || tot.Unmatched != tot.Records || tot.Unlocated != tot.ServerErrors {
				t.Fatal(tot)
			}
		}
		var seen int
		for _, hit := range r.Results {
			seen += len(hit.PreviousRows) + len(hit.CurrentRows)
		}
		if seen != len(rows) {
			t.Fatal("lost rows")
		}
	})
}

func TestTrafficSnapshotStatusEvidence(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("svc/routes.go", `package main
import "net/http"
func setup(){
 http.HandleFunc("GET /books", func(w http.ResponseWriter, r *http.Request){
 `+strings.Repeat("if blocked(r){w.WriteHeader(403);return}\n", 10)+`
 w.WriteHeader(500)
 })
}`)
	p := &Project{dir: f.dir, sourceOnly: true}
	rows := []mcp.TrafficRow{{Route: "GET /books", Status: 403, Count: 100}, {Route: "GET /books", Status: 500, Count: 1}}
	brief, err := p.CompareTraffic(t.Context(), mcp.TrafficComparisonRequest{Current: rows, Previous: rows, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	a := brief.(TrafficComparison)
	if len(a.Results) != 1 || a.Results[0].WriteCount != 11 || len(a.Results[0].PossibleWrites) != 0 {
		t.Fatal(a)
	}
	f.write("svc/routes.go", "package main")
	for _, q := range []string{"GET /books", "", "books"} {
		detail, err := p.CompareTraffic(t.Context(), mcp.TrafficComparisonRequest{ID: a.ID, Query: q, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		b := detail.(TrafficComparison)
		h := b.Results[0]
		if h.WriteCount != 11 || (q != "" && (len(h.PossibleWrites) != 8 || h.PossibleWrites[0].Status != 500)) || (q == "" && len(h.PossibleWrites) != 0) {
			t.Fatal(h)
		}
		if q == "" {
			if h.NextWrites != nil {
				t.Fatal(h)
			}
			continue
		}
		if h.NextWrites["traffic_id"] != a.ID || h.NextWrites["write_group"] != 1 || h.NextWrites["offset"] != 8 {
			t.Fatal(h.NextWrites)
		}
		page, err := p.CompareTraffic(t.Context(), mcp.TrafficComparisonRequest{ID: a.ID, WriteGroup: 1, Offset: 8, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		got := page.(TrafficWritePage)
		if got.ID != a.ID || got.Operation != h.Operation || got.Registration != h.Registration || got.WriteCount != 11 || got.Offset != 8 || got.Next != nil || len(got.Writes) != 3 || got.Writes[0].Line != 12 || got.Writes[2].Line != 14 {
			t.Fatal(got)
		}
	}
	for _, req := range []mcp.TrafficComparisonRequest{
		{ID: a.ID, WriteGroup: 2, Limit: 1},
		{ID: a.ID, WriteGroup: 1, Offset: 11, Limit: 1},
		{ID: "stale", WriteGroup: 1, Offset: 8, Limit: 1},
	} {
		if _, err := p.CompareTraffic(t.Context(), req); err == nil {
			t.Fatal(req)
		}
	}
}

func TestTrafficResponseFilterPreservesTotals(t *testing.T) {
	source := CheckoutContext{Scope: "commit", Commit: "head", responseCodes: map[routeIdentity][]string{}}
	var rows []mcp.TrafficRow
	for i, op := range []string{"GET /books", "GET /authors", "GET /shelves", "GET /loans"} {
		reg := fmt.Sprintf("server.go:%d", i+1)
		hit := ContextHit{Producer: "shop", Operation: op, Registration: reg}
		if i < 3 {
			hit.SpecPath = "openapi.yaml"
			source.responseCodes[routeIdentity{"shop", op, reg}] = []string{"200"}
		}
		source.Results = append(source.Results, hit)
		rows = append(rows, mcp.TrafficRow{Route: op, Status: 201, Count: int64(i + 1)})
	}
	report := compareTraffic(matchTraffic(source, rows), rows, 2)
	summary := report.page(mcp.TrafficComparisonRequest{Limit: 1})
	if summary.Current.Checked != 3 || summary.Current.Unlisted != 3 || summary.Previous.Unlisted != 3 || summary.UnlistedArguments["traffic_id"] != report.ID || summary.UnlistedArguments["response_check"] != "unlisted" || summary.Results[0].StatusMatches != nil {
		t.Fatal(summary)
	}
	for i := range 3 {
		r := report.page(mcp.TrafficComparisonRequest{Limit: 1, ResponseCheck: "unlisted", Offset: i})
		if !reflect.DeepEqual(r.Previous, summary.Previous) || !reflect.DeepEqual(r.Current, summary.Current) || r.Matched != 3 || len(r.Results) != 1 || r.Results[0].StatusMatches[201] != "unlisted" || r.UnlistedArguments != nil || r.Preflight == nil || r.Preflight.Locations[0].Line != i+1 {
			t.Fatal(r)
		}
		if i < 2 && (r.Next["response_check"] != "unlisted" || r.Next["offset"] != i+1) || i == 2 && r.Next != nil {
			t.Fatal(r.Next)
		}
	}
	for _, q := range []string{"books", "loans"} {
		r := report.page(mcp.TrafficComparisonRequest{Limit: 1, Query: q})
		if (q == "loans") != (r.UnlistedArguments == nil) || q == "books" && r.UnlistedArguments["query"] != "books" {
			t.Fatal(r)
		}
	}
}

func TestTrafficCompetingContracts(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("shop/server.ts", `router.get('/orders', list)`)
	const doc = `openapi: 3.0.3
info: {title: Orders, version: "1"}
paths:
  /orders:
    get:
      responses:
        '200': {description: example}
`
	f.write("shop/a.yaml", doc)
	p := &Project{dir: f.dir, sourceOnly: true}
	rows := []mcp.TrafficRow{{Route: "GET /orders", Status: 404, Count: 1}}
	check := func(want string) {
		t.Helper()
		r, err := p.trafficReport(t.Context(), rows, false, 0)
		if err != nil || len(r.Results) != 1 || r.Results[0].ResponseCheck != want {
			t.Fatalf("%v %+v", err, r)
		}
	}
	check("unlisted")
	f.write("shop/b.yaml", strings.Replace(doc, "'200'", "'404'", 1))
	check("unverified")
	f.write("shop/b.yaml", doc+"  /orders: {}\n")
	check("unverified")
}
