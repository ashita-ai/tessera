package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestResponseStructRollout(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/main.go"
	const client = "services/storefront/api.ts"
	const model = "services/catalog/item.go"
	p.write("compose.yaml", preflightBookshopCompose)
	p.write(src, responseWriterFixture)
	p.write(client, `export async function get() {
 const r=await fetch("/items/1");
 const body=await r.json();
 return body.item;
}`)
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	const dto = "package main\ntype Detail struct {\n Item int `json:\"item\"`\n ID string `json:\"id\"`\n}\n"
	const literal = `map[string]any{
		"item": 42,
		"id": "example",
	}`
	updated := strings.Replace(responseWriterFixture, literal, `Detail{ID:"example"}`, 1)
	// Keep both revisions self-contained. Add the type to the tracked file
	// for the map-to-struct migration, then move it into its own file.
	withType := func(typ string) string { return updated + strings.TrimPrefix(typ, "package main\n") }
	p.write(src, withType(dto))
	compatible := runPreflight(t, project, mcp.PreflightRequest{ExpectedBase: base, Freeze: true})
	if compatible.Gate != "pass" || compatible.Review.Coverage.ResponsesCompared != 2 || compatible.Review.Coverage.ResponsesUnresolved != 0 {
		t.Fatalf("compatible %+v", compatible.Review)
	}
	omitted := strings.Replace(dto, `"item"`, `"item,omitempty"`, 1)
	p.write(src, withType(omitted))
	at := func(file string, line int, freeze bool) PreflightReport {
		t.Helper()
		return runPreflight(t, project, mcp.PreflightRequest{File: file, Line: line, ExpectedBase: base, Freeze: freeze})
	}
	for _, frozen := range []bool{false, true} {
		out := at(client, 4, frozen)
		if (out.Gate == "fail") != frozen || out.Status != "needs_review" || out.MatchedReview.MatchedTotal != 1 || out.MatchedReview.Coverage.OptionalKeys != 1 || out.MatchedReview.Coverage.RemovedKeys != 0 {
			t.Fatalf("optional %+v", out.MatchedReview)
		}
		f := out.MatchedReview.Findings[0]
		if f.Rule != "GO_RESPONSE_KEY_MADE_OPTIONAL" || f.Field != "item" || f.Evidence[0].Base != src+":9" || f.Evidence[1].PossibleRead.Location != client+":4" || !strings.Contains(f.Action, "zero") {
			t.Fatalf("optional %+v", f)
		}
		keys := out.Impact.Results[0].ResponseKeys
		if len(keys) != 1 || !keys[0].Optional || !keys[0].Declared || keys[0].Location != f.Evidence[0].Target || keys[0].Writer != src+":8" {
			t.Fatalf("keys %+v", keys)
		}
	}
	for _, mode := range []string{"any", "breaking"} {
		raw, err := project.Watch(t.Context(), mcp.WatchRequest{ExpectedBase: base, Service: "catalog", Operation: "GET /items/{id}", ControlOperation: "GET /items", Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		w := raw.(AgentWatchReport)
		if w.BaseCommit != base || w.Control.Status != "unchanged" || mode == "breaking" && w.Target.Signal != "none" || mode == "any" && (w.Target.Signal != "source_hint" || !strings.HasPrefix(w.Target.Reasons[0], "GO_RESPONSE_KEY_MADE_OPTIONAL")) {
			t.Fatalf("%s %+v", mode, w)
		}
	}
	head := p.save()
	clean, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	h := runPreflight(t, clean, mcp.PreflightRequest{}).RecentHistory
	if h == nil || len(h.Entries) != 1 || h.Entries[0].OptionalKeys != 1 || h.Entries[0].RemovedKeys != 0 || h.Entries[0].Head != head {
		t.Fatalf("history %+v", h)
	}
	replay := runPreflight(t, clean, mcp.PreflightRequest{Commit: head, ExpectedBase: base, Freeze: true})
	if replay.Gate != "fail" || replay.Review.Coverage.OptionalKeys != 1 {
		t.Fatalf("replay %+v", replay)
	}
	p.write(src, updated)
	p.write(model, omitted)
	migrated := p.save()
	p.write(model, strings.Replace(omitted, "item,omitempty", "product,omitempty", 1))
	check, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	out := runPreflight(t, check, mcp.PreflightRequest{File: client, Line: 4, ExpectedBase: migrated, Freeze: true})
	if out.Gate != "fail" || out.MatchedReview.Coverage.RemovedKeys != 1 {
		t.Fatalf("renamed %+v", out)
	}
	var found bool
	for _, f := range out.MatchedReview.Findings {
		if f.Rule == "GO_RESPONSE_KEY_REMOVED" && f.Path == model+":3" && f.Field == "item" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing route evidence %+v", out.MatchedReview)
	}
	p.write(model, omitted+"func (Detail) MarshalJSON() ([]byte,error) { return nil,nil }\n")
	gap := runPreflight(t, check, mcp.PreflightRequest{File: client, Line: 4, ExpectedBase: migrated, Freeze: true})
	if gap.Gate != "fail" || gap.MatchedReview.Coverage.RemovedKeys != 0 || gap.MatchedReview.Coverage.ResponsesUnresolved != 1 {
		t.Fatalf("gap %+v", gap.MatchedReview)
	}
}

func TestHistoryChecksSeparateResponseTags(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/catalog/detail.go"
	const src = "services/catalog/main.go"
	const handler = `map[string]any{
		"item": 42,
		"id": "example",
	}`
	p.write("compose.yaml", preflightBookshopCompose)
	p.write(src, strings.Replace(responseWriterFixture, handler, "Detail{}", 1))
	const dto = "package main\ntype Detail struct {Item int `json:\"item\"`}\ntype Internal struct {Ignored int `json:\"ignored\"`}\n"
	p.write(file, dto)
	p.save()
	optional := strings.Replace(dto, "item", "item,omitempty", 1)
	p.write(file, optional)
	changed := p.save()
	p.write(file, strings.Replace(optional, "ignored", "ignored,omitempty", 1))
	other := p.save()
	h, err := RecentHistory(t.Context(), p.dir, other)
	if err != nil {
		t.Fatal(err)
	}
	if h.Routes != (HistoryRouteSearch{Candidates: 2, Checked: 2}) {
		t.Fatalf("route candidates %+v", h.Routes)
	}
	found := false
	for _, entry := range h.Entries {
		if entry.Head == changed && entry.OptionalKeys == 1 {
			found = true
		}
		if entry.Head == other && entry.OptionalKeys != 0 {
			t.Fatalf("unrelated model attributed to route: %+v", entry)
		}
	}
	if !found {
		t.Fatalf("tag edit missed %+v", h.Entries)
	}
}
