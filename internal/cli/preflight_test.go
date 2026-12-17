package cli

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestPreflightCommand(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/routes.go"
	p.write(src, `package main
import ("net/http"; "encoding/json")
func routes(){http.HandleFunc("GET /items",list)}
func list(w http.ResponseWriter, r *http.Request){
	json.NewEncoder(w).Encode(map[string]any{"items":1})
}
`)
	const client = "services/browser/client.ts"
	p.write(client, "fetch('/items')\n")
	base := p.save()
	p.write(src, "package main\n")
	run := func(wantError bool, args ...string) localreview.PreflightReport {
		t.Helper()
		cmd := NewRootCmd()
		cmd.SetArgs(append([]string{"preflight", "--local", p.dir}, args...))
		var out bytes.Buffer
		cmd.SetOut(&out)
		err := cmd.ExecuteContext(t.Context())
		if (err != nil) != wantError {
			t.Fatalf("%v: %v %s", args, err, out.String())
		}
		var report localreview.PreflightReport
		if out.Len() > 0 {
			if err := json.Unmarshal(out.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
		}
		return report
	}
	clientReport := run(false, "./"+client+":1", "--expected-base", base)
	mcpReport := preflightReply(t, localSession(t, p.dir, []string{`{"name":"tessera_preflight","arguments":{"file":"services/browser/client.ts","line":1}}`})[0])
	if !reflect.DeepEqual(clientReport, mcpReport) || clientReport.MatchedReview == nil || clientReport.MatchedReview.MatchedTotal != 1 {
		t.Fatalf("CLI %+v MCP %+v", clientReport, mcpReport)
	}
	if got := run(true, "--freeze"); got.Gate != "fail" || got.Base != base || got.Review == nil || got.Review.Coverage.Missing != 1 {
		t.Fatalf("failed gate %+v", got)
	}
	head := p.save()
	if got := run(false, "--head", head); got.Head != head || got.Base != base || got.Status != "needs_review" {
		t.Fatalf("head %+v", got)
	}
	for _, args := range [][]string{{"../secret"}, {"x:0"}, {"x:bad"}, {":42"}, {"--expected-base", base}, {"--limit", "11"}} {
		if got := run(true, args...); got.Gate != "" {
			t.Fatalf("unexpected gate %+v", got)
		}
	}
}
