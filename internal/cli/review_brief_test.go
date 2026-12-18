package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestBreakingRuleSummaryUsesWholeReviewAndRetrievableIDs(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/catalog/openapi.yaml"
	const header = "openapi: 3.0.3\ninfo: {title: Catalog, version: '1'}\npaths:\n"
	before := header
	for _, path := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		before += "  /" + path + ": {get: {responses: {'200': {description: ok}}}}\n"
	}
	p.write(file, before+`  /last:
    get:
      responses:
        '200':
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties:
                  title: {type: string}
`)
	p.save()
	p.write(file, header+`  /last:
    get:
      responses:
        '200':
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties: {}
`)
	head := p.save()
	first := localSession(t, p.dir, []string{
		`{"name":"tessera_review","arguments":{"limit":1}}`,
		`{"name":"tessera_review","arguments":{"limit":1,"offset":5}}`,
	}, "--head", head)
	var a, z localreview.Brief
	if json.Unmarshal(first[0].Result.Structured, &a) != nil || json.Unmarshal(first[1].Result.Structured, &z) != nil || len(a.BreakingRules) != 2 || a.BreakingRules[0].Count != 7 || a.BreakingRules[1].Count != 1 || a.BreakingRules[1].Rule != "RESPONSE_FIELD_REMOVED" || a.Next != 1 || a.Coverage.Breaking != 8 || a.Gate != "fail" || !slices.Equal(a.BreakingRules, z.BreakingRules) {
		t.Fatalf("unexpected rule summary %s %s", first[0].Result.Structured, first[1].Result.Structured)
	}
	for _, rule := range a.BreakingRules {
		detail := localSession(t, p.dir, []string{`{"name":"tessera_review","arguments":{"finding_id":"` + rule.FindingID + `"}}`}, "--head", head)
		var r localreview.Brief
		if json.Unmarshal(detail[0].Result.Structured, &r) != nil || len(r.Findings) != 1 || r.Findings[0].ID != rule.FindingID || r.Findings[0].Rule != rule.Rule || len(r.BreakingRules) > 0 || r.Total != a.Total || r.Gate != a.Gate {
			t.Fatalf("bad detail %s", detail[0].Result.Structured)
		}
	}
}

func TestReviewPagingAcrossCLIAndMCP(t *testing.T) {
	p := newRangeFixture(t)
	const path = "services/catalog/routes.ts"
	p.write(path, "router.get('/a',a)\nrouter.get('/b',b)\nrouter.get('/c',c)\n")
	base := p.save()
	p.write(path, "router.get('/c',c)\n")
	replies := localSession(t, p.dir, []string{`{"name":"tessera_preflight","arguments":{"limit":1}}`})
	var pre localreview.PreflightReport
	if err := json.Unmarshal(replies[0].Result.Structured, &pre); err != nil || pre.Review == nil || pre.Review.NextArguments == nil {
		t.Fatalf("preflight %s %v", replies[0].Result.Structured, err)
	}
	next, err := json.Marshal(pre.Review.NextArguments)
	if err != nil {
		t.Fatal(err)
	}
	query := `{"name":"tessera_review","arguments":` + string(next) + `}`
	cli := []string{"review", p.dir, "-f", "brief", "--offset", "1", "--expected-review", pre.Review.ReviewID}
	text, err := runCLI(t, cli...)
	if err != nil {
		t.Fatal(err)
	}
	var b localreview.Brief
	if err = json.Unmarshal([]byte(text), &b); err != nil || b.Base != base || len(b.Findings) != 1 || b.ReviewID != pre.Review.ReviewID {
		t.Fatalf("CLI %s %v", text, err)
	}
	call := localSession(t, p.dir, []string{query})[0].Result
	var m localreview.Brief
	if err = json.Unmarshal(call.Structured, &m); err != nil || m.Findings[0].ID != b.Findings[0].ID || m.NextArguments != nil {
		t.Fatalf("MCP %s %v", call.Structured, err)
	}
	p.write(path, "router.get('/b',b)\n")
	if _, err = runCLI(t, cli...); err == nil || !strings.Contains(err.Error(), "expected_review mismatch") {
		t.Fatalf("stale CLI %v", err)
	}
	if call = localSession(t, p.dir, []string{query})[0].Result; !call.Failed || !strings.Contains(call.Content[0].Text, "expected_review mismatch") {
		t.Fatalf("stale MCP %+v", call)
	}
}
