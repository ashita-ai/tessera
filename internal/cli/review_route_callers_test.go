package cli

import (
	"strings"
	"testing"
)

func TestFreezeRouteAndCallerEdits(t *testing.T) {
	p := newRangeFixture(t)
	const get = "router.get('/books', read)\n"
	const other = "router.get('/authors', list)\n"
	const client = "services/store/client.ts"
	const books = "fetch('http://catalog/books')\n"
	const authors = "fetch('http://catalog/authors')\n"
	p.write(freezeRoutes, get+other)
	p.write(client, books+authors)
	p.save()

	none := func(flags ...string) {
		t.Helper()
		if b, err := freezeCLI(t, p, flags...); err != nil || b.Total != 0 || b.Status != "no_findings" {
			t.Fatalf("unexpected finding: %+v %v", b, err)
		}
	}
	p.write(client, authors)
	none("--freeze") // Only the caller changed.
	p.write(freezeRoutes, get+other+"// Edited outside the registration\n")
	p.write(client, "// Added before the call\n"+books+"// Added after the call\n"+authors)
	none("--freeze") // No base caller line touched.
	p.write(client, authors)
	none() // Ordinary reviews do not include co-edit hints.

	check := func(flags ...string) {
		t.Helper()
		b, err := freezeCLI(t, p, append(flags, "--freeze")...)
		if err != nil || b.Status != "needs_review" || b.Total != 1 || b.Coverage.Missing != 0 || b.Coverage.Callers != "base_revision" {
			t.Fatalf("expected only nonblocking co-edit: %+v %v", b, err)
		}
		f := b.Findings[0]
		if f.Rule != "CALLER_AND_ROUTE_FILE_EDITED" || f.Kind != "http_route" || f.Path != freezeRoutes+":1" || f.Operation != "GET /books" ||
			!strings.Contains(f.Action, "do not establish") || len(f.Evidence) != 1 || f.Evidence[0].Call != client+":1" || f.Evidence[0].Registration != f.Path {
			t.Fatalf("wrong base evidence: %+v", f)
		}
	}
	check()
	head := p.save()
	p.write(client, books+authors)
	p.write(freezeRoutes, other)
	check("--head", head) // Ignore current files when reviewing a commit.
	p.write(client, authors)
	if b, err := freezeCLI(t, p, "--freeze", "--base", head+"^1"); err == nil || b.Total != 1 || b.Findings[0].Rule != "REGISTRATION_MISSING" {
		t.Fatalf("removed route duplicated as a retained route: %+v %v", b, err)
	}
}

func TestFreezeCallerLinesRespectLiteralPathsAndOldHunks(t *testing.T) {
	p := newRangeFixture(t)
	const quoted = "client/reader [a] α.ts"
	const other = "client/reader a α.ts"
	const deleted = "client/deleted.ts"
	p.write(quoted, "keep\nold\n-- a/other.ts\nkeep2\nold2\n")
	p.write(other, "old\n")
	p.write(deleted, "old\n")
	base := p.save()
	p.write(quoted, "keep\nnew\nkeep2\nnew2\n")
	p.write(other, "new\n")
	p.git("rm", "-q", deleted)
	p.git("config", "diff.interHunkContext", "8")
	got, err := changedCallerLines(t.Context(), p.dir, base, "", map[string][]int{quoted: {5, 2, 4, 1, 3}, deleted: {1}})
	if err != nil || len(got) != 4 || !got[quoted+":2"] || !got[quoted+":3"] || !got[quoted+":5"] || !got[deleted+":1"] {
		t.Fatalf("wrong base lines: %+v %v", got, err)
	}
	if _, err := changedCallerLines(t.Context(), p.dir, "HEAD", "", map[string][]int{quoted: {1}}); err == nil {
		t.Fatal("caller diff accepted a mutable ref")
	}
	if _, err := changedCallerLines(t.Context(), p.dir, base, "", map[string][]int{".": {1}}); err == nil {
		t.Fatal("caller diff accepted a project-wide path")
	}
}
