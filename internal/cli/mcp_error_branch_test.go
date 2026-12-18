package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestMCPGoErrorBranch(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/catalog/handlers.go"
	const original = `package catalog
import("errors";"net/http";"shop/stock")
func buy(w http.ResponseWriter, req *http.Request) {
    err:=check(req)
    // check here
    commit()
}
func browse(w http.ResponseWriter, req *http.Request) {
    w.WriteHeader(200)
}
`
	const guard = `if errors.Is(err, stock.ErrLow) {
        writeError(w,http.StatusConflict,"private-message")
        return
    }`
	p.write("services/catalog/router.go", `package catalog
import "net/http"
func register() {
 http.HandleFunc("POST /items/{id}",buy)
 http.HandleFunc("GET /items/{id}",browse)
}
`)
	p.write(file, original)
	p.write("services/catalog/buy_test.go", `package catalog
import("testing";"net/http";"net/http/httptest")
func TestLow(t *testing.T) {
    req:=httptest.NewRequest(http.MethodPost,"/items/private-value",nil)
    req.SetPathValue("id","private-value")
    buy(httptest.NewRecorder(),req)
}
`)
	p.write("services/basket/app.ts", `fetch('/items/1',{method:"POST"})
fetch('/items/1')`)
	base := p.save()
	changed := strings.Replace(original, "// check here", guard, 1)
	p.write(file, changed)
	const check = `{"name":"tessera_preflight","arguments":{"freeze":true}}`
	const watch = `{"name":"tessera_watch","arguments":{"service":"catalog","operation":"POST /items/{id}","control_operation":"GET /items/{id}"}}`
	got := localSession(t, p.dir, []string{check, watch, strings.Replace(watch, `"service":`, `"mode":"breaking","service":`, 1),
		`{"name":"tessera_repair","arguments":{"tests":true}}`,
		`{"name":"tessera_preflight","arguments":{"file":"services/catalog/handlers.go","line":6}}`,
		`{"name":"tessera_preflight","arguments":{"file":"services/catalog/handlers.go","line":12}}`,
	})
	for _, reply := range got {
		if strings.Contains(string(reply.Result.Structured), "private-") {
			t.Fatal("leaked source data")
		}
	}
	pf := preflightReply(t, got[0])
	if pf.Status != "needs_review" || pf.Gate != "pass" || pf.Review.Coverage.ErrorBranches != 1 || pf.Review.Coverage.HandlersCompared != 2 || pf.Review.Total != 1 {
		t.Fatal(string(got[0].Result.Structured))
	}
	f := pf.Review.Findings[0]
	if f.Rule != "GO_ERROR_BRANCH_ADDED" || !strings.Contains(f.Summary, "stock.ErrLow") || f.Watch == nil || f.Watch.ExpectedBase != base || f.Path != file+":5" || len(f.Evidence) != 2 || f.Evidence[1].Call != "services/basket/app.ts:1" {
		t.Fatalf("finding %+v", f)
	}
	w := watchReply(t, got[1])
	if w.Target.Signal != "source_hint" || w.Control == nil || w.Control.Status != "unchanged" || len(w.Preview) != 1 || w.Preview[0].Delivered {
		t.Fatal(string(got[1].Result.Structured))
	}
	if w := watchReply(t, got[2]); w.Target.Signal != "none" || len(w.Preview) != 0 {
		t.Fatal("changed breaking-only watch")
	}
	var repair localreview.RepairReport
	if json.Unmarshal(got[3].Result.Structured, &repair) != nil || len(repair.Tasks) != 1 || len(repair.Tasks[0].Candidates) != 1 || repair.Tasks[0].Candidates[0].Args[4] != "^TestLow$" {
		t.Fatal(string(got[3].Result.Structured))
	}
	if preflightReply(t, got[4]).Status != "needs_review" || preflightReply(t, got[5]).Status != "located" {
		t.Fatalf("bad location match %s %s", got[4].Result.Structured, got[5].Result.Structured)
	}
	head := p.save()
	history := preflightReply(t, localSession(t, p.dir, []string{`{"name":"tessera_preflight","arguments":{}}`})[0])
	if history.RecentHistory == nil || len(history.RecentHistory.Entries) == 0 || history.RecentHistory.Entries[0].Example.FindingID != f.ID {
		t.Fatalf("history %+v", history)
	}
	for _, tc := range []struct{ source, rule string }{
		{strings.Replace(changed, "http.StatusConflict", "400", 1), "GO_ERROR_STATUS_CHANGED"},
		{original, "GO_ERROR_BRANCH_NOT_FOUND"},
		{strings.Replace(changed, "err:=check", "\n    err:=check", 1), ""},
		{strings.Replace(changed, "http.StatusConflict", "409", 1), ""},
	} {
		p.write(file, tc.source)
		got := preflightReply(t, localSession(t, p.dir, []string{check})[0])
		if got.Base != head || tc.rule == "" && got.Review.Total != 0 || tc.rule != "" && (got.Review.Total != 1 || got.Review.Findings[0].Rule != tc.rule) {
			t.Fatalf("rule %s, review %+v", tc.rule, got.Review)
		}
	}
}
