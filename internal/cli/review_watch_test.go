package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestReviewWatchUsesBaselineAndExactContract(t *testing.T) {
	p := newRangeFixture(t)
	const first = "services/catalog/v1.yaml"
	p.write(first, callerSpec)
	p.write("services/catalog/v2.yaml", callerSpec)
	p.write("services/reader/api.ts", "fetch('/books/42')")
	p.write(freezeRoutes, "router.get('/legacy', read)\n")
	base := p.save()
	p.write(first, strings.Replace(callerSpec, "    get: {}\n", "", 1))
	p.write(freezeRoutes, freezePost)
	head := p.save()
	p.write(first, callerSpec)
	p.write(freezeRoutes, "router.get('/legacy', read)\n")
	p.save()
	result, _ := freezeCLI(t, p, "--head", head)
	if len(result.Findings) != 2 {
		t.Fatalf("expected both changes: %+v", result)
	}
	for _, f := range result.Findings {
		if f.Watch == nil || f.Watch.Service != "catalog" || f.Watch.Operation != f.Operation {
			t.Fatalf("missing arguments: %+v", f)
		}
		args, err := json.Marshal(f.Watch)
		if err != nil {
			t.Fatal(err)
		}
		call := fmt.Sprintf(`{"name":"tessera_watch","arguments":{%s,"commit":%q}}`, args[1:len(args)-1], head)
		replies := localSession(t, p.dir, []string{`{"name":"tessera_history"}`, call})
		view := watchReply(t, replies[1])
		if view.BaseCommit != base || view.HeadCommit != head || view.Target.Status != "changed" || len(view.Preview) != 1 || view.Preview[0].Delivered {
			t.Fatalf("preview: %+v", view)
		}
		if f.Kind == "breaking" {
			if f.Watch.SpecPath != first || view.Target.Signal != "breaking_contract" || len(view.Target.Calls) != 0 || view.Target.Unknown == "" {
				t.Fatalf("wrong version or caller attribution: %+v", view)
			}
		} else if f.Watch.SpecPath != "" || view.Target.Signal != "missing_registration" {
			t.Fatalf("wrong registration: %+v", view)
		}
	}
}

func TestReviewWatchSkipsAmbiguousOrUnsafeTargets(t *testing.T) {
	const key = "GET /books"
	const spec = "catalog/openapi.yaml"
	op := reviewOperation{"catalog", key}
	original := domain.RouteMatch{ServiceName: op.service, Operation: op.key, SpecPath: spec, Route: key, Location: "catalog/app.ts:3"}
	test := func(idx reviewCallerIndex, ops ...string) *watchArguments {
		change := domain.DiffChange{Severity: domain.SeverityBreaking, AffectedOperations: ops}
		r := reviewReport{Files: []reviewFile{{beforeName: spec, Diff: &domain.DiffResult{IsBreaking: true, Changes: []domain.DiffChange{change}}}}}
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
	project, err := newLocalProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	request := mcp.WatchRequest{Service: "catalog", Operation: "POST /books", Mode: "breaking"}
	run := func(want string) agentWatchReport {
		t.Helper()
		v, err := project.Watch(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		got := v.(agentWatchReport)
		if got.Target.Status != want {
			t.Fatalf("watch: %+v", got)
		}
		return got
	}
	run("changed")
	old := project.pinnedReview
	if old == nil || old.candidate == nil {
		t.Fatal("missing snapshot")
	}
	request.Operation = "GET /books/{id}"
	run("unchanged")
	request.Destination = "team"
	request.Mode = "source"
	request.ControlOperation = "POST /books"
	view := run("changed")
	if old != project.pinnedReview || view.Preview[0].Destination != "team" || view.Control == nil || view.Control.Signal != "missing_registration" {
		t.Fatalf("stale preview: %+v", view)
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
	if old == project.pinnedReview {
		t.Fatal("reused a different baseline")
	}
	if _, err := project.Review(t.Context(), "", "", 1, 0, true); err != nil || project.pinnedReview == nil || project.pinnedReview.candidate != nil {
		t.Fatal("confused a freeze with a watch")
	}
	project, err = newLocalProject(t.Context(), p.dir, base, "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	request = mcp.WatchRequest{Service: "catalog", Operation: "POST /books"}
	for _, status := range []string{"changed", "unchanged"} {
		run(status)
		if project.pinnedReview != nil {
			t.Fatal("cached working files")
		}
		p.write(freezeRoutes, freezeGet+freezePost)
	}
}
