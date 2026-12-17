package localreview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestResponseTypeReview(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/main.go"
	const client = "services/storefront/api.ts"
	p.write("compose.yaml", preflightBookshopCompose)
	p.write(src, responseWriterFixture)
	p.write(client, `export async function get() {
 const r=await fetch("/items/1");
 const body=await r.json();
 const id = body.id;
 return body.item;
}`)
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	at := func(line int, freeze bool) PreflightReport {
		t.Helper()
		return runPreflight(t, project, mcp.PreflightRequest{File: client, Line: line, ExpectedBase: base, Freeze: freeze})
	}
	for _, value := range []string{"-1.5", "r.PathValue(\"id\")"} {
		p.write(src, strings.Replace(responseWriterFixture, "42", value, 1))
		if out := at(5, true); out.Gate != "pass" || out.MatchedReview.Coverage.ChangedTypes != 0 {
			t.Fatalf("unexpected type finding %+v", out.MatchedReview)
		}
	}
	p.write(src, strings.Replace(responseWriterFixture, "42", `"do-not-export-value"`, 1))
	var id string
	for _, freeze := range []bool{false, true} {
		out := at(5, freeze)
		r := out.MatchedReview
		if (out.Gate == "fail") != freeze || out.Status != "needs_review" || r == nil || r.MatchedTotal != 1 || r.Coverage.ChangedTypes != 1 || r.Coverage.RemovedKeys != 0 || r.Coverage.Breaking != 0 {
			t.Fatalf("%+v", r)
		}
		f := r.Findings[0]
		id = f.ID
		if f.Rule != "GO_RESPONSE_TYPE_CHANGED" || f.Field != "item" || f.Watch == nil || len(f.Evidence) < 2 || f.Evidence[1].PossibleRead.Location != client+":5" {
			t.Fatalf("%+v", f)
		}
		e := f.Evidence[0]
		if e.BaseType != "number" || e.TargetType != "string" || e.Base != src+":9" || e.Target != src+":9" {
			t.Fatalf("%+v", e)
		}
		data, err := json.Marshal(out)
		if err != nil || strings.Contains(string(data), "do-not-export-value") {
			t.Fatal("unsafe report", err)
		}
	}
	if out := at(4, true); out.Gate != "fail" || out.MatchedReview.MatchedTotal != 0 {
		t.Fatalf("unrelated read %+v", out)
	}
	for _, mode := range []string{"any", "breaking"} {
		raw, err := project.Watch(t.Context(), mcp.WatchRequest{ExpectedBase: base, Service: "catalog", Operation: "GET /items/{id}", ControlOperation: "GET /items", Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		w := raw.(AgentWatchReport)
		if w.Control.Status != "unchanged" || mode == "breaking" && w.Target.Signal != "none" || mode == "any" && (w.Target.Signal != "source_hint" || !strings.HasPrefix(w.Target.Reasons[0], "GO_RESPONSE_TYPE_CHANGED item")) {
			t.Fatalf("%+v", w)
		}
	}
	head := p.save()
	clean, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	h := runPreflight(t, clean, mcp.PreflightRequest{}).RecentHistory
	if h == nil || len(h.Entries) != 1 || h.Entries[0].ChangedTypes != 1 || h.Entries[0].Head != head || h.Entries[0].Example.FindingID != id {
		t.Fatalf("history %+v", h)
	}
	replay := runPreflight(t, clean, mcp.PreflightRequest{Commit: head, ExpectedBase: base, Freeze: true})
	if replay.Gate != "fail" || replay.Review.Findings[0].ID != id {
		t.Fatalf("replay %+v", replay)
	}
}
