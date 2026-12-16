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
