package cli

import (
	"context"
	"errors"
	"reflect"
	"testing"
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

	project, err := newLocalProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	read := func(commit, id string, freeze bool) reviewBrief {
		t.Helper()
		result, err := project.Review(t.Context(), commit, id, 1, 0, freeze)
		if err != nil {
			t.Fatal(err)
		}
		return result.(reviewBrief)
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
	if _, err = project.Review(ctx, "", "", 1, 0, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("served a canceled request: %v", err)
	}
	if _, err = project.Review(t.Context(), head, "", 1, 0, false); err == nil {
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
	project, err := newLocalProject(t.Context(), p.dir, base, "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, freeze := range []bool{false, true} {
		for _, body := range []string{callerSpec, "openapi: 3.0.3\npaths: {}\n", callerSpec} {
			p.write(file, body)
			got, err := project.Review(t.Context(), "", "", 1, 0, freeze)
			if err != nil {
				t.Fatal(err)
			}
			if project.pinnedReview != nil || (got.(reviewBrief).Gate == "pass") != (body == callerSpec) {
				t.Fatalf("stale working comparison: %+v", got)
			}
		}
	}
}

func TestLocalReviewRetriesFailedScans(t *testing.T) {
	for _, r := range []*reviewReport{
		{HeadCommit: "abc"},
		{HeadCommit: "abc", RouteScan: &reviewRouteScan{Error: "failed"}},
		{HeadCommit: "abc", RouteScan: &reviewRouteScan{}, CallerScan: &reviewCallerScan{Error: "failed"}},
		{HeadCommit: "abc", RouteScan: &reviewRouteScan{}, WireScan: &reviewWireScan{Error: "failed"}},
	} {
		if r.reusableForPages() {
			t.Fatalf("should retry scan failure: %+v", r)
		}
	}
}
