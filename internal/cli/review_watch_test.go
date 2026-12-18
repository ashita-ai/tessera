package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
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

func TestCopyWatchFromHistoryAndConfiguredRange(t *testing.T) {
	p := newRangeFixture(t)
	p.write(freezeRoutes, freezeGet+freezePost)
	base := p.save()
	p.write(freezeRoutes, freezeGet)
	head := p.save()
	p.write(freezeRoutes, freezeGet+freezePost)
	restored := p.save()
	const history = `{"name":"tessera_history"}`
	const configured = `{"name":"tessera_review"}`
	selected := fmt.Sprintf(`{"name":"tessera_review","arguments":{"commit":%q}}`, head)
	flags := []string{"--base", base, "--head", head}
	// The same scan can back both requests. Binding the commit for one
	// response must not alter another response or the review identity.
	rows := localSession(t, p.dir, []string{history, selected, configured, selected}, flags...)
	var calls []string
	var reviewID string
	for i, row := range rows[1:] {
		var b localreview.Brief
		if row.Result.Failed || json.Unmarshal(row.Result.Structured, &b) != nil || len(b.Findings) != 1 || b.ReviewID == "" || i > 0 && b.ReviewID != reviewID {
			t.Fatalf("review %d %+v", i, row.Result.Content)
		}
		reviewID = b.ReviewID
		w := b.Findings[0].Watch
		if w == nil || w.ExpectedBase != base || i == 1 && (w.ExpectedHead != head || w.Commit != "") || i != 1 && (w.Commit != head || w.ExpectedHead != "") {
			t.Fatalf("selection %d %+v", i, w)
		}
		args, err := json.Marshal(w)
		if err != nil {
			t.Fatal(err)
		}
		calls = append(calls, fmt.Sprintf(`{"name":"tessera_watch","arguments":%s}`, args))
	}
	for _, row := range localSession(t, p.dir, append([]string{history}, calls...), flags...)[1:] {
		view := watchReply(t, row)
		if view.HeadCommit != head || view.BaseCommit != base || view.Target.Signal != "missing_registration" {
			t.Fatalf("wrong comparison %+v", view)
		}
	}
	// The restored checkout would silently report no signal if history
	// selection or the configured head assertion were lost.
	for _, other := range [][]string{{"--base", base}, {"--base", base, "--head", restored}} {
		replies := localSession(t, p.dir, []string{history, calls[0], calls[1]}, other...)
		if got := watchReply(t, replies[1]); got.HeadCommit != head || got.Target.Signal != "missing_registration" {
			t.Fatalf("history %+v", got)
		}
		if r := replies[2].Result; !r.Failed || !strings.Contains(r.Content[0].Text, "expected_head mismatch") {
			t.Fatalf("accepted different target %+v", r.Content)
		}
	}
	const check = `{"name":"tessera_watch","arguments":{"service":"catalog","operation":"POST /books","expected_head":%q}}`
	for _, wanted := range []string{"working_tree", "HEAD", head[:8]} {
		row := localSession(t, p.dir, []string{fmt.Sprintf(check, wanted)}, flags...)[0]
		if !row.Result.Failed || !strings.Contains(row.Result.Content[0].Text, "expected_head") {
			t.Fatalf("accepted %s", wanted)
		}
	}
}
