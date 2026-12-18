package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestNewKeyWithStrictBaseReader(t *testing.T) {
	p := newRangeFixture(t)
	p.write("go.mod", "module example.org/shop\n")
	const file = "model/order.go"
	const server = "services/catalog/server.go"
	const original = "package model\ntype Order struct {\n ID string `json:\"id\"`\n}\n"
	const handler = `package catalog
import (
 "encoding/json"
 "net/http"
 "example.org/shop/model"
)
func routes(mux *http.ServeMux) {
 mux.HandleFunc("POST /orders", create)
 mux.HandleFunc("PUT /orders", replace)
}
func create(w http.ResponseWriter, r *http.Request){
 var req model.Order
 dec := json.NewDecoder(r.Body)
 dec.DisallowUnknownFields()
 if err := dec.Decode(&req); err != nil { http.Error(w, "invalid order", 400) }
}
func replace(w http.ResponseWriter, r *http.Request){
 var req model.Order
 json.NewDecoder(r.Body).Decode(&req)
}
`
	p.write(file, original)
	p.write(server, handler)
	base := p.save()
	// Relaxing the check in the new handler cannot protect a running old one.
	p.write(server, strings.Replace(handler, "dec.DisallowUnknownFields()", "", 1))
	p.write(file, strings.Replace(original, "\n}", "\n Priority string `json:\"priority,omitempty\"`\n}", 1))
	head := p.save()
	r, err := Review(t.Context(), p.dir, Options{Head: head, Callers: true})
	if err != nil || r.WireScan == nil || len(r.WireScan.Groups) != 1 {
		t.Fatalf("review = %+v, %v", r, err)
	}
	if r.GateError(false) != nil || r.GateError(true) == nil {
		t.Fatalf("default and fail-wire gates = %v, %v", r.GateError(false), r.GateError(true))
	}
	b, err := r.Brief(BriefPage{Limit: 5}, false)
	if err != nil || b.Base != base || b.Head != head || b.Gate != "pass" || len(b.Findings) != 1 {
		t.Fatalf("brief = %+v, %v", b, err)
	}
	f := b.Findings[0]
	if f.Rule != "JSON_STRICT_ADDITION" || len(f.Evidence) != 1 || f.FieldTest == nil || f.FieldTest.Direction != "new_to_old" || f.FieldTest.Outcome != "strict_unknown_key" || f.FieldTest.Payload != `{"priority":"demo"}` {
		t.Fatalf("wrong advisory: %+v", f)
	}
	e := f.Evidence[0]
	if e.Kind != "handler" || e.Operation != "POST /orders" || e.StrictAt != server+":14" || e.Decode != server+":15" || e.Target != file+":4" || e.Symbol != "model.Order.Priority" {
		t.Fatalf("wrong evidence: %+v", e)
	}
	md := b.Markdown()
	if !strings.Contains(md, "DisallowUnknownFields") || !strings.Contains(md, server+":14") || strings.Contains(md, "PUT /orders") {
		t.Fatal(md)
	}
	project, err := NewProject(t.Context(), p.dir, base, head, false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, location := range []mcp.PreflightRequest{{File: file, Line: 4}, {File: server, Line: 14}, {File: server, Line: 15}} {
		got := runPreflight(t, project, location)
		if got.Gate != "pass" || got.MatchedReview == nil || got.MatchedReview.MatchedTotal != 1 || got.MatchedReview.Findings[0].ID != f.ID {
			t.Fatalf("preflight missed %v: %+v", location, got)
		}
	}
	frozen := runPreflight(t, project, mcp.PreflightRequest{File: file, Line: 4, Freeze: true})
	if frozen.Gate != "fail" || !frozen.Freeze {
		t.Fatalf("freeze passed: %+v", frozen)
	}
	unaffected := runPreflight(t, project, mcp.PreflightRequest{File: server, Line: 19})
	if unaffected.MatchedReview != nil && unaffected.MatchedReview.MatchedTotal != 0 {
		t.Fatalf("permissive reader got advisory: %+v", unaffected)
	}
}

func TestStrictAdditionControls(t *testing.T) {
	const src = "package shop\nimport \"encoding/json\"\ntype order struct { ID string `json:\"id\"` }\nfunc read(r Reader) error {\n var o order\n d:=json.NewDecoder(r)\n d.DisallowUnknownFields()\n return d.Decode(&o)\n}\n"
	for _, tt := range []struct {
		name, base, key string
		want            int
	}{
		{"strict", src, "priority", 1},
		{"case folded key", src, "Id", 0},
		{"permissive", strings.Replace(src, "d.DisallowUnknownFields()", "", 1), "priority", 0},
		{"custom codec", src + "func (*order) UnmarshalJSON(data []byte) error {return nil}\n", "priority", 0},
		{"conditional", strings.Replace(src, "d.DisallowUnknownFields()", "if enabled {d.DisallowUnknownFields()}", 1), "priority", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newRangeFixture(t)
			p.write("order.go", tt.base)
			p.save()
			p.write("order.go", strings.Replace(tt.base, " }", "; Priority string `json:\""+tt.key+"\"` }", 1))
			r, err := Review(t.Context(), p.dir, Options{})
			if err != nil || r.WireScan == nil || len(r.WireScan.Groups) != tt.want {
				t.Fatalf("unexpected groups for %s: %+v %v", tt.name, r.WireScan, err)
			}
		})
	}
}

func TestStrictAdditionHistoryRequiresSamePackageEvidence(t *testing.T) {
	p := newRangeFixture(t)
	p.write("go.mod", "module example.org/shop\n")
	p.write("catalog/read.go", `package catalog
import "encoding/json"
func parse(r Reader, target any) error {
 dec:=json.NewDecoder(r)
 dec.DisallowUnknownFields()
 return dec.Decode(target)
}
`)
	p.write("catalog/server.go", `package catalog
func create(r Reader) error {
 var item order
 return parse(r, &item)
}
`)
	const original = "package catalog\ntype order struct {\n ID string `json:\"id\"`\n}\n"
	p.write("catalog/model.go", original)
	base := p.save()
	p.write("catalog/model.go", strings.Replace(original, "\n}", "\n Priority string `json:\"priority,omitempty\"`\n}", 1))
	head := p.save()
	ctx := t.Context()
	h, err := RecentHistory(ctx, p.dir, head)
	if err != nil || len(h.Entries) != 1 || h.Entries[0].Groups != 1 || h.Entries[0].Example.Rule != "JSON_STRICT_ADDITION" || !strings.Contains(h.Entries[0].Summary, `"priority"`) {
		t.Fatalf("history missing strict reader: %+v %v", h, err)
	}
	row := h.Entries[0]
	r, err := Review(ctx, p.dir, Options{Base: base, Head: head, Callers: true})
	if err != nil {
		t.Fatal(err)
	}
	page, err := r.Brief(BriefPage{ID: row.Example.FindingID, Limit: 1}, false)
	if err != nil || len(page.Findings) != 1 || page.Findings[0].ID != row.Example.FindingID || len(page.Findings[0].Evidence) != 1 {
		t.Fatal(page, err)
	}
	e := page.Findings[0].Evidence[0]
	if e.Decode != "catalog/server.go:4" || e.StrictAt != "catalog/read.go:5" || e.Helper != "catalog/read.go:6" {
		t.Fatalf("lost helper evidence: %+v", e)
	}
	if !evidenceMatchesFile(e, "catalog/read.go", 6) || !strings.Contains(page.Markdown(), e.Helper) {
		t.Fatal(page.Markdown())
	}
}
