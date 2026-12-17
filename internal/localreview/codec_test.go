package localreview

import (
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
