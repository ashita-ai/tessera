package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

const responseWriterFixture = `package main
import ("net/http"; "encoding/json")
func register(mux *http.ServeMux) {
	mux.HandleFunc("GET /items/{id}", detail)
	mux.HandleFunc("GET /items", list)
}
func detail(w http.ResponseWriter, r *http.Request) {
	send(w, http.StatusOK, map[string]any{
		"item": 42,
		"id": "example",
	})
}
func list(w http.ResponseWriter, r *http.Request) {
	json.NewEncoder(w).Encode(map[string]any{"items": []string{}})
}
func send(w http.ResponseWriter, status int, body any) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}
`

func TestAgentResponseMapReview(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", preflightBookshopCompose)
	const src = "services/catalog/main.go"
	const client = "services/storefront/api.ts"
	p.write(src, responseWriterFixture)
	p.write(client, `async function load<T>(path: string, options?: RequestInit): Promise<T> {
		const res = await fetch(path, {...options, headers: {Accept:"application/json"}})
		return res.json()
	}
	load<Item>("/items/36")
	load<Item[]>("/items")
	`)
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	start := runPreflight(t, project, mcp.PreflightRequest{File: src, Line: 9})
	if start.Impact.Total != 1 || len(start.Impact.Results[0].ResponseKeys) != 1 || start.Impact.Results[0].ResponseKeys[0].Field != "item" || start.Impact.Results[0].ResponseKeys[0].Encode != src+":18" {
		t.Fatalf("clean handler evidence %+v", start.Impact)
	}
	p.write(src, strings.Replace(responseWriterFixture, `"item"`, `"product"`, 1))
	call := runPreflight(t, project, mcp.PreflightRequest{File: client, Line: 5})
	if call.Base != base || call.Status != "needs_review" || call.Gate != "pass" || call.MatchedReview == nil || call.MatchedReview.MatchedTotal != 1 || len(call.WatchTargets) != 1 {
		t.Fatalf("caller preflight %+v, matched %+v", call, call.MatchedReview)
	}
	f := call.MatchedReview.Findings[0]
	if f.Rule != "GO_RESPONSE_KEY_REMOVED" || f.Field != "item" || f.Operation != "GET /items/{id}" || f.Watch == nil || len(f.Evidence) != 2 || f.Evidence[0].Base != src+":9" || f.Evidence[0].Target != src+":8" || f.Evidence[0].Encode != src+":18" || f.Evidence[1].Call != client+":5" || f.Evidence[1].FieldUsage != "unverified" {
		t.Fatalf("finding %+v", f)
	}
	frozen := runPreflight(t, project, mcp.PreflightRequest{File: src, Line: 9, Freeze: true})
	if frozen.Gate != "fail" || frozen.MatchedReview == nil || frozen.MatchedReview.MatchedTotal != 1 || frozen.MatchedReview.Findings[0].ID != f.ID || frozen.MatchedReview.Coverage.Breaking != 0 || frozen.MatchedReview.Coverage.ResponsesCompared != 2 {
		t.Fatalf("freeze %+v, matched %+v", frozen, frozen.MatchedReview)
	}
	raw, err := project.Review(t.Context(), mcp.ReviewRequest{FindingID: f.ID, Limit: 1, Offset: 1})
	if err != nil {
		t.Fatal(err)
	}
	page := raw.(Brief)
	if len(page.Findings) != 1 || len(page.Findings[0].Evidence) != 1 || page.Findings[0].Evidence[0].Call != client+":5" {
		t.Fatalf("page %+v", page)
	}
	control := runPreflight(t, project, mcp.PreflightRequest{File: client, Line: 6})
	if control.MatchedReview == nil || control.MatchedReview.MatchedTotal != 0 || control.Impact.Total != 1 {
		t.Fatalf("control %+v", control)
	}
	for _, file := range []string{client, src} {
		unknown := runPreflight(t, project, mcp.PreflightRequest{File: file, Line: 1, Freeze: true})
		if unknown.Gate != "fail" || unknown.Impact.Total != 0 || unknown.MatchedReview.MatchedTotal != 0 || unknown.MatchedReview.OtherFindings != 1 {
			t.Fatalf("unrelated line in %s: %+v, matched %+v", file, unknown, unknown.MatchedReview)
		}
	}
	checkWatch := func(mode, signal string) {
		t.Helper()
		w, err := project.Watch(t.Context(), mcp.WatchRequest{Service: f.Watch.Service, Operation: f.Watch.Operation, ControlOperation: "GET /items", Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		result := w.(AgentWatchReport)
		if result.BaseCommit != base || result.Target.Signal != signal || result.Control == nil || result.Control.Status != "unchanged" {
			t.Fatalf("watch %+v", result)
		}
	}
	checkWatch("any", "source_hint")
	checkWatch("breaking", "none")
	p.write(src, strings.Replace(responseWriterFixture, `"item": 42`, `dynamicKey: 42`, 1))
	gap := runPreflight(t, project, mcp.PreflightRequest{Freeze: true})
	if gap.Status != "incomplete" || gap.Gate != "fail" || gap.Review.Coverage.RemovedKeys != 0 || gap.Review.Coverage.ResponsesUnresolved != 1 || gap.Review.Findings[0].Rule != "GO_RESPONSE_MAP_UNRESOLVED" {
		t.Fatalf("dynamic key %+v", gap.Review)
	}
	checkWatch("any", "incomplete")
	p.write(src, strings.Replace(responseWriterFixture, `"item": 42`, `"extra": 0, "item": 42`, 1))
	checkWatch("any", "none")
	if c := runPreflight(t, project, mcp.PreflightRequest{Freeze: true}); c.Gate != "pass" || c.Status != "no_findings" {
		t.Fatalf("additive change %+v", c)
	}
	p.write(src, strings.Replace(responseWriterFixture, `"items"`, `"data"`, 1))
	head := p.save()
	pinned, err := NewProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	p.write(src, responseWriterFixture)
	out := runPreflight(t, pinned, mcp.PreflightRequest{})
	if out.Head != head || out.Base != base || out.Review == nil || len(out.Review.Findings) != 1 || out.Review.Findings[0].Field != "items" || out.Review.Findings[0].Operation != "GET /items" {
		t.Fatalf("committed %+v", out)
	}
}

func TestRecentResponseMapReplay(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/main.go"
	p.write(src, responseWriterFixture)
	base := p.save()
	p.write(src, strings.Replace(responseWriterFixture, `"item"`, `"product"`, 1))
	head := p.save()
	p.write(src, strings.Replace(responseWriterFixture, `"item"`, `computedKey`, 1))
	p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	h := runPreflight(t, project, mcp.PreflightRequest{}).RecentHistory
	if h == nil || h.Incomplete != 1 || len(h.Entries) != 2 || h.Entries[0].Head != head || h.Entries[0].RemovedKeys != 1 || h.Entries[1].ResponsesUnresolved != 1 {
		t.Fatalf("history %+v", h)
	}
	for _, row := range h.Entries {
		raw, err := project.Review(t.Context(), mcp.ReviewRequest{Commit: row.Head, ExpectedBase: row.Base, FindingID: row.Example.FindingID, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		b := raw.(Brief)
		if len(b.Findings) != 1 || b.Findings[0].ID != row.Example.FindingID || b.Findings[0].Rule != row.Example.Rule || b.Head != row.Head || b.Base != row.Base {
			t.Fatalf("replay %+v", b)
		}
	}
	if h.Entries[0].Base != base || h.Entries[0].Example.Field != "item" {
		t.Fatalf("unexpected comparison %+v", h.Entries[0])
	}
}

func TestResponseMapRouteShapeAndRead(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", preflightBookshopCompose)
	const src = "services/catalog/main.go"
	const client = "services/storefront/api.ts"
	p.write(src, responseWriterFixture)
	p.write(client, `async function title() {
	const response = await fetch("/items/1")
	const body = await response.json()
	return body.item
}`)
	p.save()
	p.write(src, strings.NewReplacer("{id}", "{key}", `"item"`, `"other"`, `"id"`, `"sku"`).Replace(responseWriterFixture))
	report, err := Review(t.Context(), p.dir, Options{Routes: true, Callers: true})
	if err != nil {
		t.Fatal(err)
	}
	b, err := report.Brief(BriefPage{Limit: 5}, false)
	if err != nil || b.Coverage.Missing != 0 || b.Coverage.RemovedKeys != 2 || len(b.Findings) != 2 {
		t.Fatalf("review %+v, %v", b, err)
	}
	for _, f := range b.Findings {
		if len(f.Evidence) != 2 || f.Evidence[1].FieldUsage != "unverified" || (f.Evidence[1].PossibleRead.Location == client+":4") != (f.Field == "item") {
			t.Fatalf("read must match only the accessed key: %+v", f)
		}
	}
}
