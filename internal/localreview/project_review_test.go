package localreview

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestLocalReviewReusesOnlyTheLastPinnedPairAndPolicy(t *testing.T) {
	p := newRangeFixture(t)
	const path = "services/catalog/openapi.yaml"
	const route = "services/catalog/routes.ts"
	p.write(path, callerSpec)
	p.write(route, "router.get('/stock', list)\n")
	base := p.save()
	p.write(route, "router.get('/shelf', list)\n")
	head := p.save()
	p.write(path, "openapi: 3.0.3\npaths: {}\n")
	last := p.save()

	project, err := NewProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	read := func(commit, id string, freeze bool) Brief {
		t.Helper()
		result, err := project.Review(t.Context(), mcp.ReviewRequest{Commit: commit, FindingID: id, Limit: 1, Freeze: freeze})
		if err != nil {
			t.Fatal(err)
		}
		return result.(Brief)
	}
	first := read("", "", false)
	stored := project.pinnedReview
	if stored == nil || len(first.Findings) != 1 || first.Gate != "pass" || first.Head != head || first.Base != base {
		t.Fatalf("first review: %+v", first)
	}
	focused := read("", first.Findings[0].ID, false)
	if focused.Findings[0].ID != first.Findings[0].ID || project.pinnedReview != stored || !reflect.DeepEqual(first, read("", "", false)) {
		t.Fatal("a page mutated or replaced a pinned review")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = project.Review(ctx, mcp.ReviewRequest{Limit: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("served a canceled request: %v", err)
	}
	if _, err = project.Review(t.Context(), mcp.ReviewRequest{Commit: head, Limit: 1}); err == nil {
		t.Fatal("cached result bypassed history selection")
	}
	if b := read("", "", true); !b.Freeze || b.Gate != "fail" || project.pinnedReview == stored {
		t.Fatalf("reused ordinary result: %+v", b)
	}
	project.listed[last] = head
	if b := read(last, "", true); b.Base != head || b.Head != last || b.Coverage.Breaking == 0 {
		t.Fatalf("reused result for another commit: %+v", b)
	}
	if b := read("", "", false); !reflect.DeepEqual(first, b) {
		t.Fatalf("lost original comparison: %+v", b)
	}
	// Two history selections can share a head with an explicit range.
	project.listed[head] = head
	if b := read(head, "", false); b.Base != head || b.Total != 0 {
		t.Fatalf("reused result with a different baseline: %+v", b)
	}
}

func TestLocalReviewRereadsWorkingTreeEvenWhenFrozen(t *testing.T) {
	p := newRangeFixture(t)
	const file = "catalog/openapi.yaml"
	p.write(file, callerSpec)
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, base, "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, freeze := range []bool{false, true} {
		for _, body := range []string{callerSpec, "openapi: 3.0.3\npaths: {}\n", callerSpec} {
			p.write(file, body)
			got, err := project.Review(t.Context(), mcp.ReviewRequest{Limit: 1, Freeze: freeze})
			if err != nil {
				t.Fatal(err)
			}
			if project.pinnedReview != nil || (got.(Brief).Gate == "pass") != (body == callerSpec) {
				t.Fatalf("stale working comparison: %+v", got)
			}
		}
	}
}

func TestLocalReviewRetriesFailedScans(t *testing.T) {
	missingPackage := newWireScan()
	missingPackage.comparePackage(t.Context(), nil, nil, nil, "catalog", nil, nil, true)
	missingReferences := newWireScan()
	attachWireUses(t.Context(), t.TempDir(), strings.Repeat("a", 40), nil, missingReferences)
	if len(missingPackage.Issues) != 1 || len(missingReferences.Issues) != 1 {
		t.Fatal("expected failed reads")
	}
	for _, r := range []*Report{
		{HeadCommit: "abc", RouteScan: &RouteScan{}, WireScan: missingPackage},
		{HeadCommit: "abc", RouteScan: &RouteScan{}, WireScan: missingReferences},
		{HeadCommit: "abc"},
		{HeadCommit: "abc", RouteScan: &RouteScan{Error: "failed"}},
		{HeadCommit: "abc", RouteScan: &RouteScan{}, CallerScan: &CallerScan{Error: "failed"}},
		{HeadCommit: "abc", RouteScan: &RouteScan{}, WireScan: &WireScan{Error: "failed"}},
	} {
		if r.reusableForPages() {
			t.Fatalf("should retry scan failure: %+v", r)
		}
	}
}

func TestExpectedBaseWithMovingHead(t *testing.T) {
	p := newRangeFixture(t)
	p.write("note", "one")
	old := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	req := mcp.ReviewRequest{ExpectedBase: old, Freeze: true, Limit: 1}
	p.write("note", "two")
	next := p.save()
	if _, err = project.Review(t.Context(), req); err == nil || project.frozenBase != "" {
		t.Fatalf("mismatch pinned baseline %q: %v", project.frozenBase, err)
	}
	req.ExpectedBase = next
	if _, err = project.Review(t.Context(), req); err != nil || project.frozenBase != next {
		t.Fatalf("failed to pin %q: %v", project.frozenBase, err)
	}
	p.write("note", "three")
	head := p.save()
	if _, err = project.Review(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	req.Freeze = false
	if _, err = project.Review(t.Context(), req); err == nil {
		t.Fatal("accepted moved HEAD")
	}
	req.Commit = head
	if _, err = project.Review(t.Context(), req); err == nil {
		t.Fatal("accepted unlisted comparison")
	}
	project.listed[head] = next
	if _, err = project.Review(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	req.ExpectedBase = old
	if _, err = project.Review(t.Context(), req); err == nil {
		t.Fatal("stale page from cached comparison")
	}
}

func TestReviewContinuationRejectsStalePages(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/main.go"
	p.write("compose.yaml", preflightBookshopCompose)
	p.write(src, responseWriterFixture)
	p.write("services/storefront/api.ts", `fetch("/items/1")`)
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	review := func(req mcp.ReviewRequest) Brief {
		t.Helper()
		raw, err := project.Review(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return raw.(Brief)
	}
	change := strings.NewReplacer(`"item"`, `"amount"`, `"id"`, `"key"`).Replace(responseWriterFixture)
	p.write(src, change)
	req := mcp.PreflightRequest{Limit: 1, Freeze: true, ExpectedBase: base}
	first := runPreflight(t, project, req).Review
	if first.ReviewID == "" || first.NextArguments == nil || first.NextArguments.ExpectedReview != first.ReviewID || first.NextArguments.ExpectedBase != base || !first.NextArguments.Freeze || first.NextArguments.Offset != 1 {
		t.Fatalf("continuation %+v", first)
	}
	second := review(*first.NextArguments)
	if second.ReviewID != first.ReviewID || second.NextArguments != nil || second.Findings[0].ID == first.Findings[0].ID {
		t.Fatalf("page two %+v", second)
	}
	req.File, req.Line = src, 9
	loc := runPreflight(t, project, req).MatchedReview
	if loc == nil || loc.ReviewID != first.ReviewID {
		t.Fatalf("location %+v", loc)
	}
	detail := review(mcp.ReviewRequest{FindingID: first.Findings[0].ID, Limit: 1, Freeze: true, ExpectedReview: loc.ReviewID})
	if detail.NextArguments == nil || detail.NextArguments.FindingID != first.Findings[0].ID || len(review(*detail.NextArguments).Findings[0].Evidence) != 1 {
		t.Fatalf("detail %+v", detail)
	}
	checkStale := func(req mcp.ReviewRequest) {
		t.Helper()
		raw, err := project.Review(t.Context(), req)
		if raw != nil || err == nil || !strings.Contains(err.Error(), "expected_review mismatch") {
			t.Fatalf("stale review %+v %v", raw, err)
		}
	}
	changedPolicy := *first.NextArguments
	changedPolicy.Freeze = false
	checkStale(changedPolicy)
	p.write(src, strings.Replace(change, `"key"`, `"id"`, 1))
	checkStale(*first.NextArguments)
	checkStale(*detail.NextArguments)
	p.write(src, change)
	head := p.save()
	project.listed[head] = base
	historical := review(mcp.ReviewRequest{Commit: head, Limit: 1, Freeze: true})
	if historical.ReviewID == first.ReviewID || historical.NextArguments.Commit != head || review(*historical.NextArguments).Head != head {
		t.Fatalf("history %+v", historical)
	}
}
