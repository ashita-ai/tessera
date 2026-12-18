package localreview

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestCleanPreflightPinsAndReusesOnlyHistory(t *testing.T) {
	p := newRangeFixture(t)
	base := writePreflightBookshop(p)
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	report, err := project.loadReview(t.Context(), "", base, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate HEAD advancing after the working tree comparison.
	p.write("notes.txt", "new work")
	head := p.save()
	old, err := project.preflightReview(t.Context(), mcp.PreflightRequest{}, report, 1)
	if err != nil || old.RecentHistory == nil || old.RecentHistory.Head != base || old.RecentHistory.Compared != 0 || old.RecentHistory.Reused {
		t.Fatal(old, err)
	}
	check := func(reused bool) {
		t.Helper()
		out := runPreflight(t, project, mcp.PreflightRequest{ExpectedBase: head})
		h := out.RecentHistory
		if h == nil || h.Head != head || h.Compared != 1 || h.Reused != reused {
			t.Fatalf("history %+v", h)
		}
	}
	check(false)
	check(true)
	oldWindow := project.historyWindow
	if _, err := project.History(t.Context(), 1, 0); err != nil || project.historyWindow == oldWindow {
		t.Fatal("explicit refresh must rescan", err)
	}
	check(true)
	breakPreflightBookshop(p)
	dirty := runPreflight(t, project, mcp.PreflightRequest{ExpectedBase: head})
	if dirty.Gate != "fail" || dirty.RecentHistory != nil || dirty.Mode != "review" {
		t.Fatal(dirty)
	}
}

func TestCleanPreflightDeepenedClone(t *testing.T) {
	p := newRangeFixture(t)
	p.write("notes.txt", "one")
	p.save()
	p.write("notes.txt", "two")
	head := p.save()
	boundary := filepath.Join(p.dir, ".git", "shallow")
	if err := os.WriteFile(boundary, []byte(head+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	check := func(count int, reused bool) {
		t.Helper()
		h := runPreflight(t, project, mcp.PreflightRequest{ExpectedBase: head}).RecentHistory
		if h == nil || h.Head != head || h.Compared != count || h.Reused != reused {
			t.Fatal(h)
		}
	}
	check(0, false)
	check(0, true)
	if err := os.Remove(boundary); err != nil {
		t.Fatal(err)
	}
	check(1, false)
	check(1, true)
}

func TestCleanPreflightRetriesOnlyUnfinishedRoutes(t *testing.T) {
	p := newRangeFixture(t)
	p.write(freezeRoutes, freezeGet+freezePost)
	p.save()
	p.write(freezeRoutes, freezeGet)
	first := p.save()
	p.write(freezeRoutes, "// retired\n")
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	check := func(full bool, reused int) {
		t.Helper()
		h := runPreflight(t, project, mcp.PreflightRequest{ExpectedBase: head}).RecentHistory
		if h == nil || h.Reused != full || h.Routes.Checked != 2 || h.Routes.Reused != reused || len(h.Entries) != 2 || h.Entries[0].Head != head || h.Entries[1].Head != first {
			t.Fatalf("unexpected replay %+v", h)
		}
		for _, e := range h.Entries {
			if e.Missing != 1 || e.Example.Rule != "REGISTRATION_MISSING" {
				t.Fatal(e)
			}
		}
	}
	check(false, 0)
	// Reproduce a partial snapshot without a timing dependency.
	partial := project.historyWindow
	partial.Routes.Checked--
	partial.Routes.Limited = true
	partial.Entries = partial.Entries[:1]
	delete(partial.completed, first)
	check(false, 1)
	if len(partial.completed) != 1 {
		t.Fatal("previous snapshot was mutated")
	}
	check(true, 2)
}
