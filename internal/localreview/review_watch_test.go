package localreview

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestReviewWatchSkipsAmbiguousOrUnsafeTargets(t *testing.T) {
	const key = "GET /books"
	const spec = "catalog/openapi.yaml"
	op := reviewOperation{"catalog", key}
	original := domain.RouteMatch{ServiceName: op.service, Operation: op.key, SpecPath: spec, Route: key, Location: "catalog/app.ts:3"}
	test := func(idx reviewCallerIndex, ops ...string) *WatchArguments {
		change := domain.DiffChange{Severity: domain.SeverityBreaking, AffectedOperations: ops}
		r := Report{Files: []File{{beforeName: spec, Diff: &domain.DiffResult{IsBreaking: true, Changes: []domain.DiffChange{change}}}}}
		idx.watchArgumentsForReview(&r)
		return r.Files[0].watches[watchOperation(change)]
	}
	idx := reviewCallerIndex{operations: map[string][]reviewOperation{spec: {op}}, owners: map[reviewOperation]int{op: 1}, matches: []domain.RouteMatch{original}}
	if w := test(idx, key); w == nil || w.Operation != key || w.SpecPath != spec {
		t.Fatal("lost single affected operation")
	}
	if test(idx, key, "GET /items") != nil {
		t.Fatal("selected a single operation for shared change")
	}
	second := original
	second.Location = "catalog/other.ts:4"
	idx.matches = append(idx.matches, second)
	if test(idx, key) != nil {
		t.Fatal("selected an ambiguous mount")
	}
	idx.matches = nil
	other := reviewOperation{"other", key}
	idx.operations[spec] = []reviewOperation{op, other}
	idx.owners[other] = 1
	if test(idx, key) != nil {
		t.Fatal("selected an ambiguous service")
	}
	for _, unsafe := range []string{"GET /books?hidden=123", "GET /*", "GET /book\ns", "GET /" + strings.Repeat("x", 270)} {
		o := reviewOperation{"catalog", unsafe}
		idx.operations[spec] = []reviewOperation{o}
		idx.owners[o] = 1
		if test(idx, unsafe) != nil {
			t.Fatal("offered unusable arguments")
		}
	}
}

func TestWatchReusesOnlyCommittedIndexes(t *testing.T) {
	p := newRangeFixture(t)
	p.write(freezeRoutes, freezeGet+freezePost)
	base := p.save()
	p.write(freezeRoutes, freezeGet+"// edited\n")
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	request := mcp.WatchRequest{Service: "catalog", Operation: "POST /books", Mode: "breaking"}
	run := func(want string) AgentWatchReport {
		t.Helper()
		v, err := project.Watch(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		got := v.(AgentWatchReport)
		if got.Target.Status != want {
			t.Fatalf("watch: %+v", got)
		}
		return got
	}
	run("changed")
	old := project.pinnedWatch
	if old == nil || old.candidate == nil {
		t.Fatal("missing snapshot")
	}
	first, err := project.Review(t.Context(), mcp.ReviewRequest{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	stored := project.pinnedReview
	if stored == nil || stored.candidate != nil || stored == old || project.pinnedWatch != old {
		t.Fatal("mixed or evicted same-pair reports")
	}
	request.Operation = "GET /books/{id}"
	run("unchanged")
	request.Destination = "team"
	request.Mode = "source"
	request.ControlOperation = "POST /books"
	view := run("changed")
	if old != project.pinnedWatch || view.Preview[0].Destination != "team" || view.Control == nil || view.Control.Signal != "missing_registration" {
		t.Fatalf("stale preview: %+v", view)
	}
	if _, err := project.Review(t.Context(), mcp.ReviewRequest{Limit: 1, ExpectedReview: first.(Brief).ReviewID}); err != nil || project.pinnedReview != stored || project.pinnedWatch != old {
		t.Fatalf("lost comparison on drilldown %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := project.Watch(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	request.Commit = head
	if _, err := project.Watch(t.Context(), request); err == nil {
		t.Fatal("bypassed commit selection")
	}
	project.listed[head] = head
	request.ControlOperation = ""
	run("unchanged")
	if old == project.pinnedWatch || project.pinnedReview != nil {
		t.Fatal("reused a different baseline")
	}
	if _, err := project.Review(t.Context(), mcp.ReviewRequest{Limit: 1, Freeze: true}); err != nil || project.pinnedReview == nil || project.pinnedReview.candidate != nil || project.pinnedWatch != nil {
		t.Fatal("confused a freeze with a watch")
	}
	project, err = NewProject(t.Context(), p.dir, base, "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	request = mcp.WatchRequest{Service: "catalog", Operation: "POST /books"}
	for _, status := range []string{"changed", "unchanged"} {
		run(status)
		if project.pinnedReview != nil || project.pinnedWatch != nil {
			t.Fatal("cached working files")
		}
		p.write(freezeRoutes, freezeGet+freezePost)
	}
}
