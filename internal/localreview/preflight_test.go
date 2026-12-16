package localreview

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/mcp"
)

const preflightBookshopSpec = `openapi: 3.0.3
info: {title: Catalog, version: "1.0.0"}
paths:
  /books/{id}:
    get:
      parameters:
        - {in: path, name: id, required: true, schema: {type: string}}
      responses:
        '200':
          description: Book
          content:
            application/json:
              schema:
                type: object
                required: [id, title]
                properties:
                  id: {type: string}
                  title: {type: string}
  /authors:
    get:
      responses:
        '200':
          description: Authors
          content:
            application/json:
              schema: {type: array, items: {type: string}}
`

const preflightBookshopMainPy = `from fastapi import FastAPI
app = FastAPI()

@app.get("/books/{id}")
def book(id: str):
    return {"id": id, "title": "The Left Hand of Darkness"}

@app.get("/authors")
def authors():
    return []
`

const preflightBookshopClientTS = `export async function bookTitle() {
  const response = await fetch("/books/42")
  const book = await response.json()
  return book.title.toUpperCase()
}
`

const preflightBookshopCompose = `services:
  catalog:
    build: ./services/catalog
  storefront:
    build: ./services/storefront
`

func writePreflightBookshop(p rangeFixture) string {
	p.write("compose.yaml", preflightBookshopCompose)
	p.write("services/catalog/openapi.yaml", preflightBookshopSpec)
	p.write("services/catalog/main.py", preflightBookshopMainPy)
	p.write("services/storefront/client.ts", preflightBookshopClientTS)
	return p.save()
}

func breakPreflightBookshop(p rangeFixture) {
	broken := strings.Replace(preflightBookshopSpec, "[id, title]", "[id]", 1)
	broken = strings.Replace(broken, "                  title: {type: string}\n", "", 1)
	p.write("services/catalog/openapi.yaml", broken)
	p.write("services/catalog/main.py", strings.Replace(preflightBookshopMainPy, `, "title": "The Left Hand of Darkness"`, "", 1))
}

func runPreflight(t *testing.T, p *Project, req mcp.PreflightRequest) PreflightReport {
	t.Helper()
	raw, err := p.Preflight(t.Context(), req)
	if err != nil {
		t.Fatalf("Preflight(%+v): %v", req, err)
	}
	return raw.(PreflightReport)
}

func TestPreflightMode1ImpactAndDiffCorrelation(t *testing.T) {
	p := newRangeFixture(t)
	base := writePreflightBookshop(p)

	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}

	// Clean working tree: Mode 1 returns impact + watch_targets without matched_review.
	clean := runPreflight(t, project, mcp.PreflightRequest{File: "services/storefront/client.ts", Line: 4})
	if clean.Mode != "impact" || clean.Status != "located" || clean.Gate != "pass" || clean.Base != base || clean.MatchedReview != nil {
		t.Fatalf("clean mode 1: %+v", clean)
	}
	if clean.Impact == nil || clean.Impact.Total != 1 || len(clean.WatchTargets) != 1 || clean.WatchTargets[0].Operation != "GET /books/{id}" || clean.WatchTargets[0].Commit != "" {
		t.Fatalf("clean mode 1 impact/watch: %+v", clean)
	}

	// Dirty working tree with breaking change on GET /books/{id}.
	breakPreflightBookshop(p)
	dirty := runPreflight(t, project, mcp.PreflightRequest{File: "services/storefront/client.ts", Line: 4})
	if dirty.Mode != "impact" || dirty.Status != "breaking" || dirty.Gate != "fail" || dirty.MatchedReview == nil {
		t.Fatalf("dirty mode 1: %+v", dirty)
	}
	if dirty.MatchedReview.MatchedTotal != 1 || dirty.MatchedReview.OtherFindings != 0 || len(dirty.MatchedReview.Findings) != 1 {
		t.Fatalf("dirty matched review: %+v", dirty.MatchedReview)
	}
	f := dirty.MatchedReview.Findings[0]
	if f.Rule != "RESPONSE_FIELD_REMOVED" || f.Operation != "GET /books/{id}" || dirty.NextAction != f.Action {
		t.Fatalf("unexpected finding/action: %+v %q", f, dirty.NextAction)
	}
	if len(dirty.WatchTargets) != 1 || dirty.WatchTargets[0].Service != "catalog" || dirty.WatchTargets[0].Operation != "GET /books/{id}" {
		t.Fatalf("unexpected watch targets: %+v", dirty.WatchTargets)
	}

	// Unaffected operation in the same handler file: matched_total=0, other_findings=1, gate still fail.
	unaffected := runPreflight(t, project, mcp.PreflightRequest{File: "services/catalog/main.py", Line: 8})
	if unaffected.Mode != "impact" || unaffected.Status != "located" || unaffected.Gate != "fail" || unaffected.MatchedReview == nil {
		t.Fatalf("unaffected mode 1: %+v", unaffected)
	}
	if unaffected.MatchedReview.Status != "no_findings" || unaffected.MatchedReview.MatchedTotal != 0 || unaffected.MatchedReview.OtherFindings != 1 || len(unaffected.MatchedReview.Findings) != 0 {
		t.Fatalf("unaffected matched review: %+v", unaffected.MatchedReview)
	}
	if !strings.Contains(strings.Join(unaffected.Unknowns, "\n"), "1 other finding(s)") {
		t.Fatalf("expected other_findings warning in unknowns: %v", unaffected.Unknowns)
	}
	if len(unaffected.WatchTargets) != 1 || unaffected.WatchTargets[0].Operation != "GET /authors" {
		t.Fatalf("expected watch target for unaffected op: %+v", unaffected.WatchTargets)
	}

	// Unaffected operation line in the SAME OpenAPI spec file must not falsely match GET /books/{id}.
	unaffectedSpec := runPreflight(t, project, mcp.PreflightRequest{File: "services/catalog/openapi.yaml", Line: 20})
	if unaffectedSpec.MatchedReview == nil || unaffectedSpec.MatchedReview.MatchedTotal != 0 || unaffectedSpec.MatchedReview.OtherFindings != 1 {
		t.Fatalf("unaffected spec line falsely matched: %+v", unaffectedSpec.MatchedReview)
	}

	// Unrelated higher-ranked findings must not drop a lower-ranked finding on req.File even with limit=1.
	p.write("services/billing/openapi.yaml", callerSpec)
	p.write("services/billing/client.ts", "fetch('/books/1')\n")
	p.write("services/billing/routes.ts", "router.get('/books/:id', getBook)\n")
	p.write("services/catalog/openapi.yaml", preflightBookshopSpec)
	p.write("services/catalog/main.py", preflightBookshopMainPy)
	p.save()
	// Break billing (with caller -> knownCallerBreak) AND break catalog GET /authors (no caller -> unlinkedBreak).
	p.write("services/billing/openapi.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	p.write("services/catalog/openapi.yaml", strings.Replace(preflightBookshopSpec, "  /authors:\n    get:\n      responses:\n        '200':\n          description: Authors\n          content:\n            application/json:\n              schema: {type: array, items: {type: string}}\n", "", 1))
	focused := runPreflight(t, project, mcp.PreflightRequest{File: "services/catalog/main.py", Line: 8, Limit: 1})
	if focused.Status != "breaking" || focused.MatchedReview == nil || focused.MatchedReview.MatchedTotal != 1 || focused.MatchedReview.OtherFindings != 1 {
		t.Fatalf("lower-ranked finding on req.File dropped under limit=1: %+v", focused)
	}
	if focused.MatchedReview.Findings[0].Operation != "GET /authors" {
		t.Fatalf("wrong matched finding: %+v", focused.MatchedReview.Findings[0])
	}
}

func TestPreflightMode1GoStructAndDeletedRoute(t *testing.T) {
	t.Run("go struct file", func(t *testing.T) {
		p := newRangeFixture(t)
		p.write("go.mod", "module example.com/shop\n\ngo 1.24\n")
		p.write("services/orders/types.go", "package orders\n\ntype Order struct {\n\tID     string `json:\"id\"`\n\tAmount int    `json:\"amount\"`\n}\n")
		p.save()
		p.write("services/orders/types.go", "package orders\n\ntype Order struct {\n\tID     string `json:\"id\"`\n\tAmount int    `json:\"amount_cents\"`\n}\n")

		project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		got := runPreflight(t, project, mcp.PreflightRequest{File: "services/orders/types.go", Line: 5})
		if got.Mode != "impact" || got.Status != "needs_review" || got.Gate != "pass" || got.MatchedReview == nil {
			t.Fatalf("go struct preflight: %+v", got)
		}
		if got.Impact.Status != "unresolved" || got.MatchedReview.MatchedTotal != 1 || got.MatchedReview.Findings[0].Rule != "JSON_RENAMED" {
			t.Fatalf("expected JSON_RENAMED match: %+v", got)
		}
		frozen := runPreflight(t, project, mcp.PreflightRequest{File: "services/orders/types.go", Freeze: true})
		if frozen.Gate != "fail" || !frozen.Freeze || frozen.MatchedReview == nil || frozen.MatchedReview.MatchedTotal != 1 {
			t.Fatalf("expected freeze gate fail on go struct rename: %+v", frozen)
		}
	})

	t.Run("deleted route", func(t *testing.T) {
		p := newRangeFixture(t)
		p.write("services/shop/routes.ts", "router.get('/books', list)\nrouter.get('/legacy', old)\n")
		p.save()
		p.write("services/shop/routes.ts", "router.get('/books', list)\n")

		project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		// File-level lookup matches REGISTRATION_MISSING.
		fileRes := runPreflight(t, project, mcp.PreflightRequest{File: "services/shop/routes.ts"})
		if fileRes.Status != "needs_review" || fileRes.MatchedReview == nil || fileRes.MatchedReview.MatchedTotal != 1 || fileRes.MatchedReview.Findings[0].Rule != "REGISTRATION_MISSING" {
			t.Fatalf("deleted route file preflight: %+v", fileRes)
		}
		// Deleted line 2 (unresolved in candidate) matches REGISTRATION_MISSING.
		line2 := runPreflight(t, project, mcp.PreflightRequest{File: "services/shop/routes.ts", Line: 2})
		if line2.MatchedReview == nil || line2.MatchedReview.MatchedTotal != 1 || line2.MatchedReview.Findings[0].Rule != "REGISTRATION_MISSING" {
			t.Fatalf("deleted route line 2 preflight: %+v", line2)
		}
		// Surviving line 1 (/books) does not falsely match /legacy removal.
		line1 := runPreflight(t, project, mcp.PreflightRequest{File: "services/shop/routes.ts", Line: 1})
		if line1.MatchedReview == nil || line1.MatchedReview.MatchedTotal != 0 || line1.MatchedReview.OtherFindings != 1 {
			t.Fatalf("surviving line 1 should not match removed route: %+v", line1.MatchedReview)
		}
	})
}

func TestPreflightMode1HistoricalCommitUsesSnapshotCoordinates(t *testing.T) {
	p := newRangeFixture(t)
	base := writePreflightBookshop(p)
	breakPreflightBookshop(p)
	breakingHead := p.save()

	// Shift client.ts lines down and restore the contract on HEAD so working-tree
	// coordinates and status completely differ from breakingHead.
	p.write("services/catalog/openapi.yaml", preflightBookshopSpec)
	p.write("services/catalog/main.py", preflightBookshopMainPy)
	p.write("services/storefront/client.ts", strings.Repeat("\n", 10)+preflightBookshopClientTS)
	p.save()

	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	// Clean preflight populates p.listed via Mode 3.
	clean := runPreflight(t, project, mcp.PreflightRequest{})
	if clean.Mode != "clean_history" || clean.RecentHistory == nil || len(clean.RecentHistory.Entries) == 0 {
		t.Fatalf("expected clean_history: %+v", clean)
	}
	// Historical commit + file must scan breakingHead's snapshot (line 4 is book.title there).
	hist := runPreflight(t, project, mcp.PreflightRequest{
		Commit: breakingHead,
		File:   "services/storefront/client.ts",
		Line:   4,
	})
	if hist.Mode != "impact" || hist.Scope != "commit" || hist.Base != base || hist.Head != breakingHead {
		t.Fatalf("historical commit scope/revisions: %+v", hist)
	}
	if hist.Status != "breaking" || hist.Gate != "fail" || hist.Impact == nil || hist.Impact.Commit != breakingHead || hist.Impact.Status != "located" {
		t.Fatalf("historical commit impact/status: %+v", hist)
	}
	if hist.MatchedReview == nil || hist.MatchedReview.MatchedTotal != 1 || hist.MatchedReview.Findings[0].Rule != "RESPONSE_FIELD_REMOVED" {
		t.Fatalf("historical commit matched review: %+v", hist.MatchedReview)
	}
	if len(hist.WatchTargets) != 1 || hist.WatchTargets[0].Commit != breakingHead || hist.WatchTargets[0].Operation != "GET /books/{id}" {
		t.Fatalf("historical commit watch targets: %+v", hist.WatchTargets)
	}
}

func TestPreflightMode2ReviewPinnedAndFreeze(t *testing.T) {
	p := newRangeFixture(t)
	const route = "services/shop/routes.ts"
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.write(route, "router.get('/books', list)\n")
	base := p.save()
	p.write(route, "router.get('/catalog', list)\n")
	head := p.save()

	// Pinned --head project reuses pinnedReview across Preflight and Review.
	pinned, err := NewProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	first := runPreflight(t, pinned, mcp.PreflightRequest{})
	stored := pinned.pinnedReview
	if first.Mode != "review" || first.Status != "needs_review" || first.Gate != "pass" || stored == nil {
		t.Fatalf("pinned mode 2: %+v", first)
	}
	second := runPreflight(t, pinned, mcp.PreflightRequest{})
	if pinned.pinnedReview != stored || second.Review == nil || second.Review.Total != first.Review.Total {
		t.Fatalf("expected pinnedReview reuse: %+v", second)
	}

	// Working-tree dirty review + freeze gate.
	working, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	p.write(route, "router.get('/other', list)\n")
	normal := runPreflight(t, working, mcp.PreflightRequest{})
	if normal.Mode != "review" || normal.Gate != "pass" || normal.Status != "needs_review" || len(normal.WatchTargets) == 0 {
		t.Fatalf("dirty working tree review: %+v", normal)
	}
	frozen := runPreflight(t, working, mcp.PreflightRequest{Freeze: true})
	if frozen.Mode != "review" || frozen.Gate != "fail" || !frozen.Freeze || working.frozenBase != head {
		t.Fatalf("frozen review: %+v (frozenBase=%q)", frozen, working.frozenBase)
	}
}

func TestPreflightMode3CleanHistory(t *testing.T) {
	t.Run("breaking commit followed by clean head", func(t *testing.T) {
		p := newRangeFixture(t)
		p.write("services/catalog/openapi.yaml", callerSpec)
		p.write("services/reader/calls.ts", "fetch('/books/42')\n")
		p.save()
		p.write("services/catalog/openapi.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
		breakingCommit := p.save()
		p.write("services/catalog/openapi.yaml", callerSpec)
		p.save()

		project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		clean := runPreflight(t, project, mcp.PreflightRequest{})
		if clean.Mode != "clean_history" || clean.Status != "no_findings" || clean.Gate != "pass" || clean.Review == nil || clean.RecentHistory == nil {
			t.Fatalf("clean_history: %+v", clean)
		}
		if len(clean.RecentHistory.Entries) == 0 || clean.RecentHistory.Entries[0].Head != breakingCommit {
			t.Fatalf("expected breaking commit first in history: %+v", clean.RecentHistory)
		}
		if !strings.Contains(clean.NextAction, breakingCommit) {
			t.Fatalf("next_action missing head_commit %s: %q", breakingCommit, clean.NextAction)
		}

		// Immediate follow-up with the returned head_commit works without calling History().
		followUp := runPreflight(t, project, mcp.PreflightRequest{Commit: breakingCommit})
		if followUp.Mode != "review" || followUp.Status != "breaking" || followUp.Gate != "fail" || followUp.Head != breakingCommit {
			t.Fatalf("follow-up commit preflight: %+v", followUp)
		}
		if len(followUp.WatchTargets) == 0 || followUp.WatchTargets[0].Commit != breakingCommit {
			t.Fatalf("expected commit on watch target: %+v", followUp.WatchTargets)
		}
	})

	t.Run("single commit repository", func(t *testing.T) {
		p := newRangeFixture(t)
		p.write("services/catalog/openapi.yaml", callerSpec)
		p.save()
		project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		clean := runPreflight(t, project, mcp.PreflightRequest{})
		if clean.Mode != "clean_history" || clean.RecentHistory == nil || clean.RecentHistory.Compared != 0 || len(clean.RecentHistory.Entries) != 0 {
			t.Fatalf("single commit repo: %+v", clean)
		}
	})

	t.Run("provisional hint caveat in next_action", func(t *testing.T) {
		p := newRangeFixture(t)
		p.write("services/catalog/openapi.yaml", partialSpec)
		p.save()
		// Introduce duplicate path AND a breaking minLength tightening on /books.
		dupAndTight := strings.Replace(partialSpec, "  /conflicting:\n    get: {}\n", "  /conflicting:\n    get: {}\n  /conflicting:\n    post: {}\n", 1)
		dupAndTight = strings.Replace(dupAndTight, "minLength: 1", "minLength: 5", 1)
		p.write("services/catalog/openapi.yaml", dupAndTight)
		hintCommit := p.save()
		p.write("services/catalog/openapi.yaml", partialSpec)
		p.save()

		project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		clean := runPreflight(t, project, mcp.PreflightRequest{})
		if clean.Mode != "clean_history" || clean.RecentHistory == nil || len(clean.RecentHistory.Entries) == 0 {
			t.Fatalf("expected partial hint history entry: %+v", clean)
		}
		if clean.RecentHistory.Entries[0].Head != hintCommit || clean.RecentHistory.Entries[0].PartialHints == 0 {
			t.Fatalf("expected PartialHints > 0 on %s: %+v", hintCommit, clean.RecentHistory.Entries[0])
		}
		if !strings.Contains(strings.ToLower(clean.NextAction), "provisional") {
			t.Fatalf("expected provisional caveat in next_action: %q", clean.NextAction)
		}
	})
}

func TestPreflightSourceOnlyDirectoryAndWorkspace(t *testing.T) {
	t.Run("non-git directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "shop.graphql"), []byte("type Query { product: ID }"), 0600); err != nil {
			t.Fatal(err)
		}
		project, err := NewProject(t.Context(), dir, "HEAD", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		overview := runPreflight(t, project, mcp.PreflightRequest{})
		if overview.Mode != "overview" || overview.Status != "overview" || overview.Overview == nil || overview.Overview.TotalMatches == 0 || overview.WatchTargets != nil || overview.MatchedReview != nil {
			t.Fatalf("directory overview: %+v", overview)
		}
		impact := runPreflight(t, project, mcp.PreflightRequest{File: "shop.graphql"})
		if impact.Mode != "impact" || impact.Status != "located" || impact.Impact == nil || impact.Impact.Total != 1 || impact.WatchTargets != nil || impact.MatchedReview != nil {
			t.Fatalf("directory impact: %+v", impact)
		}
	})

	t.Run("empty non-git directory", func(t *testing.T) {
		project, err := NewProject(t.Context(), t.TempDir(), "HEAD", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		overview := runPreflight(t, project, mcp.PreflightRequest{})
		if overview.Mode != "overview" || overview.Status != "empty" || overview.Overview == nil || overview.Overview.TotalMatches != 0 {
			t.Fatalf("empty directory overview: %+v", overview)
		}
	})

	t.Run("multi-path workspace", func(t *testing.T) {
		ws, err := discovery.OpenWorkspace([]string{"../../testdata/storefront", "../../testdata/specs/catalog.yaml"})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		project := NewWorkspaceProject(ws)
		overview := runPreflight(t, project, mcp.PreflightRequest{})
		if overview.Mode != "overview" || overview.Scope != "workspace" || overview.Status != "overview" || overview.Overview == nil || overview.Overview.TotalMatches == 0 {
			t.Fatalf("workspace overview: %+v", overview)
		}
		impact := runPreflight(t, project, mcp.PreflightRequest{File: "storefront/client.ts", Line: 2})
		if impact.Mode != "impact" || impact.Scope != "workspace" || impact.Status != "located" || impact.Impact == nil || impact.Impact.Total != 1 || impact.WatchTargets != nil {
			t.Fatalf("workspace impact: %+v", impact)
		}
	})
}

func TestPreflightValidationAndConfinement(t *testing.T) {
	p := newRangeFixture(t)
	head := writePreflightBookshop(p)
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []mcp.PreflightRequest{
		{Line: 1},
		{File: "services/storefront/client.ts", Line: -1},
		{File: "../escape.ts"},
		{File: "/etc/passwd"},
		{File: ".git/HEAD"},
		{File: `services\storefront\client.ts`},
		{File: "services/storefront/client.ts:4"},
		{Commit: "HEAD"},
		{Commit: head},
	} {
		if _, err := project.Preflight(t.Context(), req); err == nil {
			t.Errorf("expected error for %+v", req)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := project.Preflight(ctx, mcp.PreflightRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	srcOnly, err := NewProject(t.Context(), t.TempDir(), "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []mcp.PreflightRequest{
		{Commit: head},
		{Freeze: true},
		{Line: 2},
	} {
		if _, err := srcOnly.Preflight(t.Context(), req); err == nil {
			t.Errorf("expected source-only rejection for %+v", req)
		}
	}
}
