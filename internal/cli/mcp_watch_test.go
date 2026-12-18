package cli

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func watchReply(t *testing.T, r localReply) localreview.AgentWatchReport {
	t.Helper()
	var view localreview.AgentWatchReport
	if r.Result.Failed || json.Unmarshal(r.Result.Structured, &view) != nil || len(view.WatchFile.Watches) != 1 {
		t.Fatalf("invalid watch response: %+v", r.Result.Content)
	}
	return view
}

func TestLocalWatchBaselineCallerAndControl(t *testing.T) {
	p := newRangeFixture(t)
	const spec = "services/catalog/openapi.yaml"
	const routes = "services/catalog/routes.ts"
	p.write(spec, callerSpec)
	p.write(routes, "router.get('/books/:id', read)\nrouter.get('/bookmarks', list)\n")
	p.write("services/reader/api.ts", "fetch('/books/42')\nfetch('/bookmarks')\n")
	base := p.save()
	p.write(routes, "router.get('/bookmarks', list)\n")
	const args = `"service":"catalog","operation":"GET /books/{id}","destination":"book-team","mode":"breaking"`
	const call = `{"name":"tessera_watch","arguments":{` + args + `,"control_operation":"GET /bookmarks"}}`
	before := p.git("status", "--porcelain")
	report := watchReply(t, localSession(t, p.dir, []string{call})[0])
	if report.BaseCommit != base || report.HeadCommit != "" || report.Target.Status != "changed" || report.Target.Signal != "missing_registration" || report.Control == nil || report.Control.Signal != "none" || report.Control.Status != "unchanged" || report.Target.Registration != routes+":1" || report.Target.SpecPath != spec {
		t.Fatalf("expected a missing handler, despite an identical spec: %+v", report)
	}
	if len(report.Target.Calls) != 1 || !reflect.DeepEqual(report.Target.Calls[0], localreview.AgentCall{Consumer: "reader", Location: "services/reader/api.ts:1"}) || len(report.Control.Calls) != 1 || report.Control.Calls[0].Location != "services/reader/api.ts:2" {
		t.Fatalf("incorrect caller scope: %+v %+v", report.Target, report.Control)
	}
	if len(report.Preview) != 1 || report.Preview[0].Delivered || report.Preview[0].Destination != "book-team" || strings.Contains(report.Preview[0].Text, "bookmarks") {
		t.Fatal(report.Preview)
	}
	if p.git("status", "--porcelain") != before {
		t.Fatal("MCP changed checkout")
	}
	file, _ := json.Marshal(report.WatchFile)
	p.write(localreview.WatchFilename, string(file))
	output, err := runCLI(t, "watch", p.dir)
	if err != nil || !strings.Contains(output, "REGISTRATION_MISSING") || strings.Contains(output, "bookmarks") {
		t.Fatalf("invalid export %s %v", output, err)
	}
	// Replay the registration removal alongside an unrelated contract edit.
	p.write(spec, strings.Replace(callerSpec, "    delete: {}\n", "", 1))
	head := p.save()
	p.write(routes, "router.get('/books/:id', read)\nrouter.get('/bookmarks', list)\n")
	historical := fmt.Sprintf(`{"name":"tessera_watch","arguments":{%s,"commit":%q}}`, args, head)
	results := localSession(t, p.dir, []string{historical, `{"name":"tessera_history"}`, historical})
	if !results[0].Result.Failed {
		t.Fatal("accepted unseen commit")
	}
	replay := watchReply(t, results[2])
	if replay.HeadCommit != head || replay.BaseCommit != base || replay.Target.Status != "changed" || replay.Control != nil {
		t.Fatalf("wrong replay %+v", replay)
	}
}

func TestLocalWatchControlNeverSubscribes(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.save()
	p.write("services/catalog/openapi.yaml", strings.ReplaceAll(callerSpec, "    get: {}\n", ""))
	const call = `{"name":"tessera_watch","arguments":{"service":"catalog","operation":"DELETE /books/{id}","control_operation":"GET /books/{id}"}}`
	r := watchReply(t, localSession(t, p.dir, []string{call})[0])
	if r.Target.Status != "unchanged" || r.Control.Status != "changed" || len(r.Preview) != 0 || !strings.Contains(r.NextAction, "control") || r.WatchFile.Watches[0].Operation != "DELETE /books/{id}" {
		t.Fatalf("%+v", r)
	}
}

func TestLocalWatchCandidateAndInvalidArguments(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.save()
	p.write("services/catalog/openapi.yaml", callerSpec+"  /new:\n    post: {}\n")
	p.git("add", ".")
	const start = `{"name":"tessera_watch","arguments":{"service":"catalog","operation":"POST /new"`
	tests := []string{start + "}}"}
	for _, arg := range []string{`"notify":true`, `"mode":"everything"`, `"mode":"source"`, `"commit":"HEAD"`, `"control_operation":"POST /new"`, `"control_operation":"GET /missing"`, `"spec_path":"../outside"`, `"destination":"https://example.invalid"`, `"file":"other"`} {
		tests = append(tests, start+","+arg+"}}")
	}
	got := localSession(t, p.dir, tests)
	r := watchReply(t, got[0])
	if r.Target.EvidenceFrom != "candidate" || r.Target.Status != "changed" || r.Target.Unknown == "" || r.WatchFile.Watches[0].Destination != "preview" {
		t.Fatalf("%+v", r)
	}
	for i, reply := range got[1:] {
		if !reply.Result.Failed {
			t.Fatalf("accepted %s", tests[i+1])
		}
	}
}

func TestLocalWatchAmbiguousService(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/one.yaml", callerSpec)
	p.write("services/catalog/two.yaml", callerSpec)
	p.write("services/reader/api.ts", "fetch('/books/42')\n")
	p.save()
	const prefix = `{"name":"tessera_watch","arguments":{"service":"catalog","operation":"GET /books/{id}"`
	got := localSession(t, p.dir, []string{prefix + "}}", prefix + `,"spec_path":"services/catalog/one.yaml"}}`})
	if !got[0].Result.Failed {
		t.Fatal("chose an arbitrary interface")
	}
	r := watchReply(t, got[1])
	if r.Target.SpecPath != "services/catalog/one.yaml" || r.Target.Unknown == "" || len(r.Target.Calls) > 0 {
		t.Fatal(r)
	}
}

func TestIncompleteWatchBlocksBatchBeforeDelivery(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.write(localreview.WatchFilename, strings.Replace(sampleWatches, "GET /bookmarks", "GET /unknown", 1))
	base := p.save()
	p.write("services/catalog/openapi.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	head := p.save()
	t.Setenv("TESSERA_SLACK_BOOK_TEAM", "")
	out, err := runCLI(t, "watch", p.dir, "--base", base, "--head", head, "--notify")
	if err == nil || !strings.Contains(err.Error(), "No notifications sent") || !strings.Contains(out, `"status":"changed"`) || !strings.Contains(out, `"status":"incomplete"`) {
		t.Fatalf("%v %s", err, out)
	}
}
