package localreview

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestHistoryVerifiesRegistrationPerService(t *testing.T) {
	p := newRangeFixture(t)
	const other = "services/other/routes.ts"
	p.write(freezeRoutes, freezeGet+freezePost)
	p.write(other, freezeGet)
	p.save()
	// A move within a service is a candidate, but its registration still exists.
	p.write(freezeRoutes, freezeGet)
	p.write("services/catalog/extra.ts", freezePost)
	p.save()
	// One provider disappears. The same route in a sibling service remains.
	p.write(freezeRoutes, "// retired")
	p.write(other, freezeGet+freezePost)
	head := p.save()
	h, err := RecentHistory(t.Context(), p.dir, head)
	if err != nil {
		t.Fatal(err)
	}
	if h.Routes != (HistoryRouteSearch{Candidates: 2, Checked: 2}) || len(h.Entries) != 1 {
		t.Fatalf("history: %+v", h)
	}
	row := h.Entries[0]
	if row.Missing != 1 || row.Head != head || row.Example.Rule != "REGISTRATION_MISSING" || !strings.HasPrefix(row.Example.Operation, "GET /books/") {
		t.Fatalf("row: %+v", row)
	}
	for _, freeze := range []bool{false, true} {
		report, err := Review(t.Context(), p.dir, Options{Head: head, Callers: true, Routes: true, Freeze: freeze})
		if err != nil {
			t.Fatalf("review: %v", err)
		}
		b, err := report.Brief(BriefPage{Limit: 5}, false)
		if err != nil {
			t.Fatalf("brief: %v", err)
		}
		gateErr := report.GateError(false)
		if (gateErr != nil) != freeze || len(b.Findings) != 1 || b.Findings[0].ID != row.Example.FindingID || b.Coverage.Missing != 1 {
			t.Fatalf("review: %+v %v", b, gateErr)
		}
	}
}

func TestHistoryRegistrationBudgetAndStablePages(t *testing.T) {
	p := newRangeFixture(t)
	var heads []string
	for i := 0; i < historyRouteLimit+2; i++ {
		p.write(freezeRoutes, fmt.Sprintf("router.get('/books/v%d', read)\n", i))
		heads = append(heads, p.save())
	}
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	page := func(offset int) *History {
		t.Helper()
		res, err := project.History(t.Context(), 1, offset)
		if err != nil {
			t.Fatal(err)
		}
		return res.(map[string]any)["history"].(*History)
	}
	first := page(0)
	if first.Routes != (HistoryRouteSearch{Candidates: historyRouteLimit + 1, Checked: historyRouteLimit, Limited: true}) || len(first.Entries) != 1 || first.Entries[0].Head != heads[len(heads)-1] {
		t.Fatalf("first: %+v", first)
	}
	next := heads[len(heads)-2]
	if _, _, err := project.comparison(next); err == nil {
		t.Fatal("accepted a commit before returning its page")
	}
	p.write(freezeRoutes, freezePost)
	newHead := p.save()
	second := page(1)
	if second.Head != first.Head || len(second.Entries) != 1 || second.Entries[0].Head != next {
		t.Fatalf("page changed: %+v", second)
	}
	if _, _, err := project.comparison(next); err != nil {
		t.Fatal(err)
	}
	if last := page(historyRouteLimit); len(last.Entries) != 0 {
		t.Fatalf("included unverified candidate: %+v", last)
	}
	if refreshed := page(0); refreshed.Head != newHead {
		t.Fatalf("failed to refresh: %+v", refreshed)
	}
}

func TestHistorySkippedRegistrationSearch(t *testing.T) {
	entries := []HistoryEntry{{Head: "head", Summary: "Contract edit"}}
	large := &historyBatch{
		edits: map[string]gitEdits{"head": {{oldName: "main.go", before: "a"}}},
		blobs: map[string][]byte{"a": make([]byte, (2<<20)+1)},
	}
	for _, batch := range []*historyBatch{nil, large} {
		got, pending := reviewHistoryRoutes(t.Context(), t.TempDir(), batch, entries, make(map[string]routeComparison))
		if len(pending) != 0 || got != (HistoryRouteSearch{Limited: true, Unscreened: 1}) || entries[0].Summary != "Contract edit" {
			t.Fatalf("skipped: %+v %+v", got, entries)
		}
	}
}

func TestUncheckedRoutesArePagedSeparately(t *testing.T) {
	p := newRangeFixture(t)
	var heads []string
	for i := 0; i < historyRouteLimit+5; i++ {
		p.write(freezeRoutes, fmt.Sprintf("router.get('/books/v%d', read)\nrouter.get('/control', ok)\n", i))
		heads = append(heads, p.save())
	}
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := project.UncheckedRoutes(t.Context(), "unknown", 1, 0); err == nil {
		t.Fatal("accepted unknown cursor")
	}
	out := runPreflight(t, project, mcp.PreflightRequest{Limit: 1})
	h := out.RecentHistory
	if h == nil || h.TotalMatches != historyRouteLimit || len(h.Entries) != 1 || h.Unchecked == nil || h.Unchecked.Total != 4 || len(h.Unchecked.Checks) != 1 || h.Unchecked.Next == nil {
		t.Fatalf("unexpected coverage %+v", h)
	}
	first := h.Unchecked.Checks[0]
	if first != (RouteReplay{Commit: heads[4], ExpectedBase: heads[3]}) {
		t.Fatalf("first %+v", first)
	}
	if _, _, err := project.comparison(heads[3]); err == nil {
		t.Fatal("unseen candidate was selectable")
	}
	p.write(freezeRoutes, freezeGet)
	p.save()
	// A branch advance must not invalidate the cached snapshot. A refresh must.
	cursor := h.Unchecked.Next.Cursor
	next := h.Unchecked.Next
	for i := 3; i >= 1; i-- {
		if next == nil || next.Cursor != cursor || next.Offset != 4-i {
			t.Fatalf("cursor %d %+v", i, next)
		}
		raw, err := project.UncheckedRoutes(t.Context(), next.Cursor, 1, next.Offset)
		if err != nil {
			t.Fatal(err)
		}
		page := raw.(map[string]any)["unchecked_routes"].(*UncheckedRoutes)
		if len(page.Checks) != 1 || page.Total != 4 || page.Checks[0] != (RouteReplay{Commit: heads[i], ExpectedBase: heads[i-1]}) {
			t.Fatalf("page %d %+v", i, page)
		}
		if _, _, err := project.comparison(heads[i]); err != nil {
			t.Fatal(err)
		}
		next = page.Next
	}
	if next != nil {
		t.Fatal("extra page")
	}
	if _, err := project.History(t.Context(), 1, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := project.UncheckedRoutes(t.Context(), cursor, 1, 1); err == nil {
		t.Fatal("accepted stale cursor")
	}
	// Full comparisons still select the exact listed pair, independent of a new HEAD.
	report := runPreflight(t, project, mcp.PreflightRequest{Commit: first.Commit, ExpectedBase: first.ExpectedBase, Freeze: true})
	if report.Head != heads[4] || report.Base != heads[3] || report.Gate != "fail" || report.Review.Coverage.Missing != 1 || report.Review.Findings[0].Operation != "GET /books/v3" {
		t.Fatalf("incorrect replay %+v", report)
	}
}

func TestHistoryAuditSeparatesNonCandidates(t *testing.T) {
	p := newRangeFixture(t)
	p.write(freezeRoutes, freezeGet)
	base := p.save()
	p.write("message.txt", "one")
	first := p.save()
	p.write(freezeRoutes, freezeGet+freezePost)
	second := p.save()
	p.write(freezeRoutes, freezeGet)
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	h := runPreflight(t, project, mcp.PreflightRequest{Limit: 1}).RecentHistory
	if h == nil || h.Compared != 3 || h.Routes.ScreenedOut != 2 || h.Routes.Unscreened != 0 || h.Routes.Checked != 1 || h.Routes.Candidates != 1 || h.Routes.Audit == nil || h.Unchecked != nil {
		t.Fatalf("missing denominators %+v", h)
	}
	if _, _, err := project.comparison(first); err == nil {
		t.Fatal("an audit cursor alone listed a commit")
	}
	page := func(cursor RouteContinuation) *UncheckedRoutes {
		t.Helper()
		raw, err := project.UncheckedRoutes(t.Context(), cursor.Cursor, 1, cursor.Offset)
		if err != nil {
			t.Fatal(err)
		}
		resp := raw.(map[string]any)
		if resp["head_commit"] != head || resp["unchecked_routes"] != nil {
			t.Fatal(raw)
		}
		return resp["route_audit"].(*UncheckedRoutes)
	}
	part := page(*h.Routes.Audit)
	if part.Total != 2 || len(part.Checks) != 1 || part.Checks[0] != (RouteReplay{Commit: second, ExpectedBase: first}) || part.Next == nil {
		t.Fatal(part)
	}
	if _, _, err := project.comparison(first); err == nil {
		t.Fatal("later page prematurely selectable")
	}
	p.write("message.txt", "two")
	p.save()
	last := page(*part.Next)
	if len(last.Checks) != 1 || last.Checks[0] != (RouteReplay{Commit: first, ExpectedBase: base}) || last.Next != nil {
		t.Fatal(last)
	}
	if _, err := project.History(t.Context(), 1, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := project.UncheckedRoutes(t.Context(), part.Next.Cursor, 1, 1); err == nil {
		t.Fatal("stale cursor accepted")
	}
	replay := runPreflight(t, project, mcp.PreflightRequest{Commit: first, ExpectedBase: base})
	if replay.Base != base || replay.Head != first || replay.Gate != "pass" {
		t.Fatal(replay)
	}
}

func TestAuditCursorBindsSelectionState(t *testing.T) {
	window := &History{Head: "head", Routes: HistoryRouteSearch{ScreenedOut: 1}, audit: []RouteReplay{{Commit: "head", ExpectedBase: "parent"}}}
	p := Project{listed: map[string]string{}, historyWindow: window}
	filtered := window.auditCursor()
	window.Routes = HistoryRouteSearch{Limited: true, Unscreened: 1}
	if _, err := p.UncheckedRoutes(t.Context(), filtered, 1, 0); err == nil {
		t.Fatal("screen failure accepted a cursor for a negative result")
	}
	raw, err := p.UncheckedRoutes(t.Context(), window.auditCursor(), 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	response := raw.(map[string]any)
	if !strings.Contains(response["scope"].(string), "unknown coverage") || response["route_audit"].(*UncheckedRoutes).Total != 1 {
		t.Fatal(response)
	}
}
