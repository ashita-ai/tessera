package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestNewReaderAgainstOldWriter(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", preflightBookshopCompose)
	const server = "services/catalog/main.go"
	const client = "services/storefront/api.ts"
	const original = `async function show(){
 const r=await fetch("/items/42")
 const body=await r.json()
 const id=body.id
 return body.item
}
fetch("/items")`
	p.write(server, responseWriterFixture)
	p.write(client, original)
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	const old = `"item": 42,`
	updated := strings.Replace(responseWriterFixture, old, old+"\n\t\t\"product\":42,", 1)
	p.write(server, updated)
	req := mcp.PreflightRequest{Freeze: true, ExpectedBase: base, Locations: []mcp.SourceLocation{
		{File: client, Line: 5}, {File: client, Line: 4}, {File: client, Line: 7}, {File: server, Line: 10},
	}}
	assertClean := func() {
		t.Helper()
		result := runPreflight(t, project, req)
		if result.Gate != "pass" || result.MatchedReview.MatchedTotal != 0 {
			t.Fatalf("false positive %+v", result.MatchedReview)
		}
	}
	assertClean()
	p.write(client, strings.Replace(original, "body.item", "body.product", 1))
	result := runPreflight(t, project, req)
	m := result.MatchedReview
	if result.Gate != "pass" || result.Status != "needs_review" || m == nil || m.Coverage.NewReads != 1 || m.MatchedTotal != 1 || m.Coverage.Breaking != 0 || m.Coverage.RemovedKeys != 0 {
		t.Fatalf("rollout %+v", m)
	}
	f := m.Findings[0]
	if f.Rule != "GO_RESPONSE_READER_FIRST" || f.Field != "product" || f.Path != client+":5" || f.Watch == nil || len(f.Evidence) != 1 || !strings.Contains(f.Action, "updated client") {
		t.Fatalf("first %+v", f)
	}
	e := f.Evidence[0]
	if e.Call != "" || e.PossibleRead.Location != "" || e.Base != server+":8" || e.Target != server+":10" || e.FieldUsage != "unverified" || e.CandidateRead == nil || e.CandidateRead.Call != client+":2" || e.CandidateRead.Read.Location != f.Path || e.CandidateRead.Key.Location != e.Target {
		t.Fatalf("mixed coordinates %+v", e)
	}
	for i, loc := range result.Locations {
		if (loc.MatchedTotal == 1) != (i == 0 || i == 3) {
			t.Fatalf("match %d %+v", i, loc)
		}
	}
	for _, mode := range []string{"any", "breaking"} {
		raw, err := project.Watch(t.Context(), mcp.WatchRequest{ExpectedBase: base, Service: f.Watch.Service, Operation: f.Watch.Operation, ControlOperation: "GET /items", Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		w := raw.(AgentWatchReport)
		if w.Control.Status != "unchanged" || w.Target.EvidenceFrom != "base" || mode == "any" && (w.Target.Signal != "source_hint" || len(w.Target.CandidateReads) != 1 || !strings.Contains(w.NextAction, "updated client")) || mode == "breaking" && (w.Target.Signal != "none" || len(w.Target.CandidateReads) != 0) {
			t.Fatalf("watch %+v", w)
		}
	}
	head := p.save()
	clean, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	h := runPreflight(t, clean, mcp.PreflightRequest{}).RecentHistory
	if h == nil || len(h.Entries) != 1 || h.Entries[0].Head != head || h.Entries[0].NewReads != 1 || h.Entries[0].Example.FindingID != f.ID {
		t.Fatalf("history %+v", h)
	}
	req.Commit = head
	replay := runPreflight(t, clean, req)
	if replay.MatchedReview.Findings[0].ID != f.ID || replay.WatchTargets[0].Commit != head {
		t.Fatalf("replay %+v", replay)
	}
}

func TestExistingReaderDoesNotBecomeNewWhenKeyArrives(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", preflightBookshopCompose)
	const server = "services/catalog/main.go"
	const client = "services/storefront/api.ts"
	p.write(server, responseWriterFixture)
	const src = `async function show(){
 const r=await fetch("/items/42")
 const body=await r.json()
 return body.product
}`
	p.write(client, src)
	p.save()
	p.write(client, "\n"+src)
	p.write(server, strings.Replace(responseWriterFixture, `"item": 42,`, `"item": 42, "product":42,`, 1))
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	report := runPreflight(t, project, mcp.PreflightRequest{Freeze: true})
	if report.Review.Coverage.NewReads != 0 || report.Gate != "pass" {
		t.Fatalf("existing read %+v", report.Review)
	}
}
