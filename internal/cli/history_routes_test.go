package cli

import (
	"fmt"
	"strings"
	"testing"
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
	h, err := recentHistory(t.Context(), p.dir, head)
	if err != nil {
		t.Fatal(err)
	}
	if h.Routes != (historyRouteSearch{Candidates: 2, Checked: 2}) || len(h.Entries) != 1 {
		t.Fatalf("history: %+v", h)
	}
	row := h.Entries[0]
	if row.Missing != 1 || row.Head != head || row.Example.Rule != "REGISTRATION_MISSING" || !strings.HasPrefix(row.Example.Operation, "GET /books/") {
		t.Fatalf("row: %+v", row)
	}
	for _, freeze := range []bool{false, true} {
		flags := []string{"--head", head}
		if freeze {
			flags = append(flags, "--freeze")
		}
		b, err := freezeCLI(t, p, flags...)
		if (err != nil) != freeze || len(b.Findings) != 1 || b.Findings[0].ID != row.Example.FindingID || b.Coverage.Missing != 1 {
			t.Fatalf("review: %+v %v", b, err)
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
	project, err := newLocalProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	page := func(offset int) *reviewHistory {
		t.Helper()
		res, err := project.History(t.Context(), 1, offset)
		if err != nil {
			t.Fatal(err)
		}
		return res.(map[string]any)["history"].(*reviewHistory)
	}
	first := page(0)
	if first.Routes != (historyRouteSearch{Candidates: historyRouteLimit + 1, Checked: historyRouteLimit, Limited: true}) || len(first.Entries) != 1 || first.Entries[0].Head != heads[len(heads)-1] {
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
	entries := []historyEntry{{Head: "head", Summary: "Contract edit"}}
	large := &historyBatch{
		edits: map[string]gitEdits{"head": {{oldName: "main.go", before: "a"}}},
		blobs: map[string][]byte{"a": make([]byte, (2<<20)+1)},
	}
	for _, batch := range []*historyBatch{nil, large} {
		got := reviewHistoryRoutes(t.Context(), t.TempDir(), batch, entries)
		if got != (historyRouteSearch{Limited: true}) || entries[0].Summary != "Contract edit" {
			t.Fatalf("skipped: %+v %+v", got, entries)
		}
	}
}
