package localreview

import (
	"reflect"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestCodecChangePreflight(t *testing.T) {
	p := newRangeFixture(t)
	p.write("model.go", "package catalog\ntype Item struct {\n ID int `json:\"id\"`\n}\ntype Author struct { Name string `json:\"name\"` }\n")
	const src = `package catalog
func (b Item) MarshalJSON() ([]byte,error) {
	return encode(b.ID,"id")
}
func unrelated() {}
func (b *Item) UnmarshalJSON(data []byte) error {
	return decode(data,"id",&b.ID)
}
`
	p.write("codec.go", src)
	base := p.save()
	p.write("codec.go", strings.ReplaceAll(src, `"id"`, `"number"`))
	pr, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	req := mcp.PreflightRequest{ExpectedBase: base, Locations: []mcp.SourceLocation{
		{File: "codec.go", Line: 7}, {File: "model.go", Line: 3}, {File: "codec.go", Line: 5}, {File: "model.go", Line: 5},
	}}
	check := func(r PreflightReport, gate string) string {
		t.Helper()
		m := r.MatchedReview
		if r.Status != "incomplete" || r.Gate != gate || m == nil || m.Coverage.WireGaps != 1 || m.Coverage.Breaking != 0 || len(m.Findings) != 1 || len(r.WatchTargets) != 0 || !strings.Contains(r.NextAction, "decoded values") {
			t.Fatalf("unexpected verdict %+v", r)
		}
		for i, loc := range r.Locations {
			if (loc.MatchedTotal == 1) != (i < 2) {
				t.Fatalf("location %d %+v", i, loc)
			}
		}
		f := m.Findings[0]
		if f.Rule != "GO_JSON_GAP" || f.Kind != "incomplete" || f.Path != "model.go:2" || len(f.Evidence) != 2 || f.FieldTest != nil || f.Watch != nil {
			t.Fatalf("wrong gap %+v", f)
		}
		if e := f.Evidence[1]; e.Kind != "custom_codec" || !e.Changed || e.Ambiguous || e.Symbol != "UnmarshalJSON" || e.Base != "codec.go:6" || e.Target != e.Base {
			t.Fatalf("method %+v", e)
		}
		return f.ID
	}
	id := check(runPreflight(t, pr, req), "pass")
	req.Freeze = true
	if check(runPreflight(t, pr, req), "fail") != id {
		t.Fatal("changed id")
	}
	req.Commit = p.save()
	pr, err = NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	history := runPreflight(t, pr, mcp.PreflightRequest{}).RecentHistory
	if history == nil || len(history.Entries) != 1 || history.Entries[0].Example.FindingID != id {
		t.Fatalf("history %+v", history)
	}
	p.write("codec.go", src)
	if check(runPreflight(t, pr, req), "fail") != id {
		t.Fatal("changed replay")
	}
}

func TestCodecInAnotherPackageLeadsToOperation(t *testing.T) {
	p := newRangeFixture(t)
	p.write("go.mod", "module example.test/shop\n")
	p.write("compose.yaml", preflightBookshopCompose)
	p.write("wire/item.go", "package wire\ntype Item struct { ID int `json:\"id\"` }\n")
	const method = `package wire
func (i Item) MarshalJSON() ([]byte,error){
	return encode(i.ID,"id")
}
func (i Item) String() string {return ""}
`
	p.write("wire/codec.go", method)
	p.write("services/catalog/routes.go", `package catalog
import (
	"net/http"
	"encoding/json"
	"example.test/shop/wire"
)
func register(){
	http.HandleFunc("GET /orders", orders)
	http.HandleFunc("GET /authors", authors)
}
func orders(w http.ResponseWriter, r *http.Request) {
	json.NewEncoder(w).Encode(wire.Item{ID:42})
}
func authors(w http.ResponseWriter, r *http.Request) {
	json.NewEncoder(w).Encode([]string{"author"})
}
`)
	p.write("services/storefront/client.js", "fetch('/orders')\nfetch('/authors')\n")
	base := p.save()
	pr, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	req := mcp.PreflightRequest{ExpectedBase: base, Locations: []mcp.SourceLocation{
		{File: "wire/codec.go", Line: 3}, {File: "services/catalog/routes.go", Line: 12},
		{File: "services/storefront/client.js", Line: 1}, {File: "services/storefront/client.js", Line: 2}, {File: "wire/codec.go", Line: 5},
	}}
	clean := runPreflight(t, pr, req)
	got := clean.Locations[0].Impact
	if got.Total != 1 || len(got.Results) != 1 || got.Results[0].Operation != "GET /orders" || got.Results[0].MatchedBy[0] != "wire_codec" || clean.Locations[4].Impact.Total != 0 {
		t.Fatalf("unexpected codec impact %+v", got)
	}
	p.write("wire/codec.go", strings.Replace(method, "id", "number", 1))
	out := runPreflight(t, pr, req)
	for i, loc := range out.Locations {
		if (i < 3) != (loc.MatchedTotal == 1) {
			t.Fatalf("location %d %+v", i, loc)
		}
	}
	f := out.MatchedReview.Findings[0]
	if f.Watch == nil || f.Watch.Operation != "GET /orders" || len(f.Evidence) != 2 || f.Evidence[1].Kind != "type_reference" || f.Evidence[1].Target != "services/catalog/routes.go:8" {
		t.Fatalf("not linked %+v", f)
	}
	watchReq := mcp.WatchRequest{ExpectedBase: base, Service: f.Watch.Service, Operation: f.Watch.Operation, ControlOperation: "GET /authors"}
	w, err := pr.Watch(t.Context(), watchReq)
	if err != nil {
		t.Fatal(err)
	}
	report := w.(AgentWatchReport)
	if report.Target.Signal != "incomplete" || report.Control.Signal != "none" || report.Control.Status != "unchanged" {
		t.Fatalf("unexpected watch %+v", report)
	}
	if pr.pinnedReview != nil || pr.pinnedWatch != nil {
		t.Fatal("retained working files")
	}
	head := p.save()
	pinned, err := NewProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	p.write("wire/codec.go", method)
	first := runPreflight(t, pinned, mcp.PreflightRequest{Freeze: true, ExpectedBase: base, Limit: 1}).Review
	stored := pinned.pinnedReview
	if stored == nil || first.Status != "incomplete" || first.Gate != "fail" || first.Findings[0].ID != f.ID {
		t.Fatalf("pinned gap %+v", first)
	}
	var watch *Report
	for i := range f.Evidence {
		raw, err := pinned.Watch(t.Context(), watchReq)
		if err != nil {
			t.Fatal(err)
		}
		result := raw.(AgentWatchReport)
		if pinned.pinnedWatch == nil || watch != nil && watch != pinned.pinnedWatch {
			t.Fatal("lost pinned watch evidence")
		}
		if !reflect.DeepEqual(result.Target, report.Target) || !reflect.DeepEqual(result.Control, report.Control) {
			t.Fatalf("pinned watch %+v", result)
		}
		watch = pinned.pinnedWatch
		page, err := pinned.Review(t.Context(), mcp.ReviewRequest{Freeze: true, ExpectedReview: first.ReviewID, FindingID: f.ID, Limit: 1, Offset: i})
		if err != nil {
			t.Fatal(err)
		}
		b := page.(Brief)
		if pinned.pinnedReview != stored || b.Status != "incomplete" || b.Gate != "fail" || !reflect.DeepEqual(b.Findings[0].Evidence, f.Evidence[i:i+1]) {
			t.Fatalf("page %d %+v", i, b)
		}
	}
}

func TestCodecLinksExcludeUntrackedCodeAndAmbiguousMethods(t *testing.T) {
	p := newRangeFixture(t)
	p.write("go.mod", "module example.test/catalog\n")
	p.write("main.go", `package main
import (
 "net/http"
 "encoding/json"
 "example.test/catalog/model"
)
func register(){
 http.HandleFunc("GET /items",items)
 http.HandleFunc("GET /authors",authors)
}
func items(w http.ResponseWriter,r *http.Request){json.NewEncoder(w).Encode(model.Item{})}
func authors(w http.ResponseWriter,r *http.Request){json.NewEncoder(w).Encode(model.Author{})}
`)
	// Both declarations share one physical line.
	p.write("model/types.go", "package model\ntype Item struct { ID int `json:\"id\"` }; type Author struct { Name string `json:\"name\"` }\n")
	const method = "package model\nfunc (i Item) MarshalJSON()([]byte,error){return encode(i.ID,\"id\")}\n"
	p.write("model/item.go", method)
	base := p.save()
	p.write("model/item.go", strings.Replace(method, "id", "item_id", 1))
	p.write("model/variant.go", method)
	p.write("preview.go", `package main
import ("net/http"; "encoding/json"; "example.test/catalog/model")
func additional(){http.HandleFunc("GET /preview", preview)}
func preview(w http.ResponseWriter,r *http.Request){json.NewEncoder(w).Encode(model.Item{})}
`)
	pr, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	r := runPreflight(t, pr, mcp.PreflightRequest{ExpectedBase: base, Locations: []mcp.SourceLocation{
		{File: "model/item.go", Line: 2}, {File: "main.go", Line: 11}, {File: "main.go", Line: 12}, {File: "preview.go", Line: 4},
	}})
	if r.Locations[0].Impact.Total != 0 || r.Locations[0].MatchedTotal != 1 {
		t.Fatalf("ambiguous method impact %+v", r.Locations[0])
	}
	for i, loc := range r.Locations[1:] {
		if loc.Impact.Total != 1 || (i == 0) != (loc.MatchedTotal == 1) {
			t.Fatalf("location %d %+v", i, loc)
		}
	}
	if len(r.MatchedReview.Findings) != 1 {
		t.Fatal(r.MatchedReview)
	}
	f := r.MatchedReview.Findings[0]
	if f.Watch == nil || f.Watch.Operation != "GET /items" || len(f.Evidence) != 2 || f.Evidence[0].Ambiguous {
		t.Fatalf("untracked evidence contaminated the comparison %+v", f)
	}
}

func TestOpaqueEmbeddedModelShowsOnlyDeclarationEvidence(t *testing.T) {
	p := newRangeFixture(t)
	p.write("model.go", "package model\ntype Book struct {\n other.Metadata\n ID int `json:\"book_id\"`\n Title string `json:\"title\"`\n}\n")
	base := p.save()
	p.write("model.go", "package model\ntype Book struct {\n other.Metadata\n}\ntype Author struct { Name string }\n")
	pr, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	req := mcp.PreflightRequest{ExpectedBase: base, Locations: []mcp.SourceLocation{{File: "model.go", Line: 3}, {File: "model.go", Line: 5}}}
	r := runPreflight(t, pr, req)
	if r.Gate != "pass" || r.Status != "incomplete" || r.MatchedReview.MatchedTotal != 1 || r.Locations[1].MatchedTotal != 0 || r.MatchedReview.Coverage.Breaking != 0 || r.MatchedReview.Coverage.Groups != 0 {
		t.Fatalf("gap %+v", r)
	}
	f := r.MatchedReview.Findings[0]
	if f.Rule != "GO_JSON_GAP" || f.FieldTest != nil || f.Watch != nil || len(f.Evidence) != 2 || !strings.Contains(r.NextAction, "embedded fields") {
		t.Fatalf("unexpected finding %+v", f)
	}
	for i, key := range []string{"book_id", "title"} {
		raw, err := pr.Review(t.Context(), mcp.ReviewRequest{ExpectedBase: base, FindingID: f.ID, Limit: 1, Offset: i, Freeze: true})
		if err != nil {
			t.Fatal(err)
		}
		page := raw.(Brief)
		if page.Gate != "fail" || page.Status != "incomplete" || len(page.Findings) != 1 || len(page.Findings[0].Evidence) != 1 || page.Next != 1-i {
			t.Fatalf("page %d %+v", i, page)
		}
		e := page.Findings[0].Evidence[0]
		if e.Kind != "removed_json_tag" || e.Base != []string{"model.go:4", "model.go:5"}[i] || e.FieldUsage != "unverified" || e.JSONKey != key || e.Target != "" || !strings.HasPrefix(e.Symbol, "Book.") {
			t.Fatalf("tag %d %+v", i, e)
		}
	}
}
