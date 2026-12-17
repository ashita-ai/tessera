package localreview

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestBatchPreflightMatchesBeforePaging(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/main.go"
	const client = "services/storefront/api.ts"
	const local = "services/storefront/new caller.ts"
	p.write("compose.yaml", preflightBookshopCompose)
	p.write(src, responseWriterFixture)
	p.write(client, `fetch('/items')
fetch('/items/42')`)
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	p.write(local, "fetch('/items')\n")
	p.write(src, strings.Replace(responseWriterFixture, `"item"`, `"product"`, 1))
	req := mcp.PreflightRequest{ExpectedBase: base, Limit: 1, Freeze: true, Locations: []mcp.SourceLocation{
		{File: client}, {File: client, Line: 1}, {File: client, Line: 2}, {File: src, Line: 9}, {File: local, Line: 1}, {File: client, Line: 99},
	}}
	report := runPreflight(t, project, req)
	if report.Gate != "fail" || report.Status != "needs_review" || report.Base != base || report.Mode != "batch" || report.Impact != nil || len(report.Locations) != len(req.Locations) {
		t.Fatalf("batch gate %+v", report)
	}
	m := report.MatchedReview
	if m == nil || m.MatchedTotal != 1 || m.OtherFindings != 0 || len(m.Findings) != 1 || m.Findings[0].Field != "item" {
		t.Fatalf("union %+v", m)
	}
	all := report.Locations[0]
	if all.Impact.Total != 2 || all.Impact.NextOffset != 1 || all.Impact.Results[0].Operation != "GET /items" {
		t.Fatalf("first page %+v", all)
	}
	for i, r := range report.Locations {
		if r.SourceLocation != req.Locations[i] {
			t.Fatalf("order %+v", r)
		}
		if i != 5 && (r.Impact.QueryTracked == nil || *r.Impact.QueryTracked != (i != 4)) {
			t.Fatalf("tracking %d: %+v", i, r.Impact)
		}
		if i == 0 || i == 2 || i == 3 {
			if r.Status != "needs_review" || r.MatchedTotal != 1 || !slices.Equal(r.FindingIDs, []string{m.Findings[0].ID}) {
				t.Errorf("missed at %d: %+v", i, r)
			}
		} else if r.MatchedTotal != 0 || len(r.FindingIDs) != 0 || (r.Status == "unresolved") != (i == 5) {
			t.Errorf("unrelated at %d: %+v", i, r)
		}
		single := runPreflight(t, project, mcp.PreflightRequest{File: r.File, Line: r.Line, ExpectedBase: base, Limit: 1, Freeze: true})
		if single.Status != r.Status || single.MatchedReview.MatchedTotal != r.MatchedTotal || !reflect.DeepEqual(*single.Impact, r.Impact) {
			t.Errorf("differs from single %d: %+v / %+v", i, r, single.Impact)
		}
	}
	req.Locations = []mcp.SourceLocation{{File: client, Line: 1}, {File: local, Line: 1}}
	control := runPreflight(t, project, req)
	if control.Gate != "fail" || control.MatchedReview.OtherFindings != 1 || control.MatchedReview.MatchedTotal != 0 || control.Status != "located" {
		t.Fatalf("unrelated failure %+v", control)
	}
	p.write(src, responseWriterFixture)
	p.write(local, "// no call")
	refreshed := runPreflight(t, project, req)
	if refreshed.Gate != "pass" || refreshed.Locations[1].Status != "unresolved" || refreshed.Status != "unresolved" {
		t.Fatalf("stale %+v", refreshed)
	}
}

func TestBatchPreflightGuardsAndIndependentLimits(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/main.go"
	p.write("compose.yaml", preflightBookshopCompose)
	p.write(src, responseWriterFixture)
	base := p.save()
	changed := strings.NewReplacer(`"item"`, `"title"`, `"id"`, `"key"`, `"items"`, `"list"`).Replace(responseWriterFixture)
	p.write(src, changed)
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	runPreflight(t, project, mcp.PreflightRequest{})
	req := mcp.PreflightRequest{ExpectedBase: base, Commit: head, Limit: 1, Locations: []mcp.SourceLocation{{File: src, Line: 8}, {File: src, Line: 14}}}
	out := runPreflight(t, project, req)
	if out.Head != head || out.Base != base || out.Scope != "commit" || out.MatchedReview == nil || out.MatchedReview.MatchedTotal != 3 || len(out.MatchedReview.Findings) != 2 || out.Locations[0].MatchedTotal != 2 || out.Locations[1].MatchedTotal != 1 {
		t.Fatalf("independent limits %+v, %+v", out.Locations, out.MatchedReview)
	}
	for _, loc := range out.Locations {
		if len(loc.FindingIDs) != 1 || !slices.ContainsFunc(out.MatchedReview.Findings, func(f BriefFinding) bool { return f.ID == loc.FindingIDs[0] }) {
			t.Fatalf("bad references %+v", loc)
		}
	}
	if len(out.WatchTargets) != 1 || out.WatchTargets[0].Commit != head {
		t.Fatalf("lost selection %+v", out.WatchTargets)
	}
	for _, loc := range out.Locations {
		for _, hit := range loc.Impact.Results {
			if w := hit.Watch; w == nil || w.Commit != head || w.ExpectedBase != base || w.ExpectedHead != "" {
				t.Fatalf("impact lost history %+v", w)
			}
		}
	}
	for _, f := range out.MatchedReview.Findings {
		if w := f.Watch; w == nil || w.Commit != head || w.ExpectedBase != base || w.ExpectedHead != "" {
			t.Fatalf("finding lost history %+v", w)
		}
	}
	req.ExpectedBase = head
	if _, err := project.Check(t.Context(), req); err == nil {
		t.Fatal("wrong base accepted")
	}
}

func TestWatchControlsRequireIndependentTrackedOperation(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/main.go"
	const client = "services/storefront/api.ts"
	const other = "services/storefront/extra.ts"
	p.write("compose.yaml", preflightBookshopCompose)
	const calls = `export async function detail() {
 const r=await fetch("/items/1");
 const body=await r.json();
 const other=body.id;
 return body.item;
}
fetch("/items");
`
	p.write(client, calls)
	p.write(src, responseWriterFixture)
	base := p.save()
	p.write(other, `fetch("/items")`)
	changed := strings.Replace(responseWriterFixture, `"item": 42`, `"item": "42"`, 1)
	p.write(src, changed)
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	run := func(commit string, loc mcp.SourceLocation, want string) {
		t.Helper()
		req := mcp.PreflightRequest{Commit: commit, ExpectedBase: base, Limit: 1, Locations: []mcp.SourceLocation{{File: client, Line: 5}, loc}}
		out := runPreflight(t, project, req)
		if len(out.WatchTargets) != 1 {
			t.Fatalf("%+v", out.WatchTargets)
		}
		w := out.WatchTargets[0]
		if w.ExpectedBase != base || w.Operation != "GET /items/{id}" || w.Commit != commit || w.ControlOperation != want {
			t.Fatalf("%+v got %+v want control %q", loc, w, want)
		}
	}
	run("", mcp.SourceLocation{File: client, Line: 4}, "")
	run("", mcp.SourceLocation{File: other, Line: 1}, "")
	run("", mcp.SourceLocation{File: client}, "")
	run("", mcp.SourceLocation{File: client, Line: 7}, "GET /items")
	p.write(src, strings.Replace(changed, `"items"`, `"rows"`, 1))
	both := runPreflight(t, project, mcp.PreflightRequest{ExpectedBase: base, Limit: 2, Locations: []mcp.SourceLocation{{File: client, Line: 5}, {File: client, Line: 7}}})
	if len(both.WatchTargets) != 2 || both.WatchTargets[0].ControlOperation != "" || both.WatchTargets[1].ControlOperation != "" {
		t.Fatalf("paired changed operations %+v", both.WatchTargets)
	}
	p.write(src, changed)
	p.git("add", src)
	p.git("commit", "-qm", "change detail")
	head := p.git("rev-parse", "HEAD")
	project.listed[head] = base
	run(head, mcp.SourceLocation{File: client, Line: 7}, "GET /items")
	_, err = project.Watch(t.Context(), mcp.WatchRequest{ExpectedBase: base, Service: "catalog", Operation: "GET /items/{id}", ControlOperation: "GET /items"})
	if err == nil || !strings.Contains(err.Error(), "expected_base mismatch") {
		t.Fatalf("watch moved to new HEAD: %v", err)
	}
}
