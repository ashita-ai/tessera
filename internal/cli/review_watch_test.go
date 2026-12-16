package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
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
