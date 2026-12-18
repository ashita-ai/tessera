package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestCLIReleaseCondition(t *testing.T) {
	testCLIReleaseCondition(t, false)
}

func TestCLISignedCondition(t *testing.T) {
	testCLIReleaseCondition(t, true)
}

func testCLIReleaseCondition(t *testing.T, signed bool) {
	t.Chdir(t.TempDir())
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := newEngineRegistry()
	c := coordinator.New(st, reg, nil, false)
	srv := httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, st, reg, c, nil, nil, nil, nil))
	defer srv.Close()
	t.Setenv("TESSERA_URL", srv.URL)
	for _, id := range []string{"shop", "checkout"} {
		if err := st.CreateService(ctx, &domain.Service{ID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	cli := func(args ...string) string {
		t.Helper()
		out, err := runCLI(t, args...)
		if err != nil {
			t.Fatalf("%v: %s %v", args, out, err)
		}
		return out
	}
	spec := func(schema string) {
		t.Helper()
		if err := os.WriteFile("shop.graphql", []byte(schema), 0600); err != nil {
			t.Fatal(err)
		}
	}
	input := []string{"--spec", "shop.graphql", "--protocol", "graphql", "--interface", "public", "--service", "shop", "-f", "json"}
	spec("type Query { order: String }")
	var pub coordinator.PublishResult
	if err := json.Unmarshal([]byte(cli(append([]string{"publish"}, input...)...)), &pub); err != nil || len(pub.Contracts) != 1 {
		t.Fatal(pub, err)
	}
	deployed := pub.Contracts[0].ID
	create := []string{"dependency", "declare", "--producer", "shop", "--consumer", "checkout", "--interface", pub.Contracts[0].InterfaceID, "--operation", "Query.order", "-f", "json"}
	var dep domain.ServiceDependency
	if err := json.Unmarshal([]byte(cli(create...)), &dep); err != nil || dep.ID == "" {
		t.Fatal(dep, err)
	}
	if _, err := runCLI(t, create...); err == nil || !strings.Contains(err.Error(), "DECLARATION_STALE") {
		t.Fatalf("duplicate declaration: %v", err)
	}
	set := []string{"dependency", "condition", dep.ID, "--trigger", "operation_change", "--if-updated-at", dep.UpdatedAt.Format(time.RFC3339Nano)}
	if signed {
		writeSigningPair(t)
		set[4] = "signed_operation_change"
		set = append(set, "--verification-key", "public.pem")
	}
	if text := cli(set...); !strings.Contains(text, "operation_change") {
		t.Fatal(text)
	}
	if _, err := runCLI(t, set...); err == nil {
		t.Fatal("stale condition accepted")
	}
	if text := cli("dependency", "list", "--consumer", "checkout", "--operation", "Query.order"); !strings.Contains(text, "operation_change") || !strings.Contains(text, dep.ID) {
		t.Fatal(text)
	}
	var agreement coordinator.StandingAgreement
	if err := json.Unmarshal([]byte(cli("dependency", "inspect", dep.ID, "-f", "json")), &agreement); err != nil || !agreement.Valid(dep.ID) || agreement.Terms.Condition == nil || agreement.Terms.Condition.Trigger.Signed() != signed {
		t.Fatal(agreement, err)
	}
	if got := cli("dependency", "inspect", dep.ID, "--sha256", agreement.SHA256); !strings.Contains(got, "--require-agreement "+dep.ID+"="+agreement.SHA256) || !strings.Contains(got, "Fields  all") {
		t.Fatal(got)
	}
	if _, err := runCLI(t, "dependency", "inspect", dep.ID, "--sha256", strings.Repeat("0", 64)); !agreementErrorCode(err, "AGREEMENT_CHANGED") {
		t.Fatal(err)
	}
	spec("type Query { order(currency: String): String }")
	out, err := runCLI(t, append([]string{"check", "--evidence"}, input...)...)
	if !errors.Is(err, ErrReviewRequired) || !strings.Contains(out, "CONSUMER_REVIEW") || !strings.Contains(out, `"disposition": "release_condition"`) {
		t.Fatalf("compatible edit %v %s", err, out)
	}
	if err := json.Unmarshal([]byte(cli(append([]string{"publish", "--commit-sha", "abc123"}, input...)...)), &pub); err != nil || pub.ChangeSet == nil {
		t.Fatal(pub, err)
	}
	if text := cli("changeset", "show", pub.ChangeSet.ID); !strings.Contains(text, "operation_change") || strings.Contains(text, "Breaking") {
		t.Fatal(text)
	}
	proposal := cli("release", "show", "--changeset", pub.ChangeSet.ID, "--proposed", "-f", "json")
	if _, err := runCLI(t, "release", "show", "--changeset", pub.ChangeSet.ID); err == nil {
		t.Fatal("unexpected publication")
	}
	ack := []string{"changeset", "ack", pub.ChangeSet.ID, "--consumer", "checkout", "--response", "approved", "--if-response", "none", "-f", "json"}
	if signed {
		if _, err := runCLI(t, ack...); err == nil {
			t.Fatal("accepted approval without a signed report")
		}
		testOfflineSigner(t, proposal)
		ack = append(ack, "--attestation", "multi.json")
	}
	if text := cli(ack...); !strings.Contains(text, `"published"`) {
		t.Fatal(text)
	}
	raw := cli("release", "show", "--changeset", pub.ChangeSet.ID, "-f", "json")
	r, err := coordinator.DecodeReceipt([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	id := r.Document.Interfaces[0].ContractID
	if other := cli("release", "show", "--contract", id, "-f", "json"); other != raw {
		t.Fatal("inconsistent lookup")
	}
	if text := cli("release", "show", "--receipt", r.ID); !strings.Contains(text, "release_condition") || !strings.Contains(text, "approved") {
		t.Fatal(text)
	}
	gate := []string{"release", "gate", "--service", "shop", "--environment", "production", "--contract", id, "--sha256", r.SHA256, "--require-baseline", "--consumer", "checkout", "--spec", "shop.graphql", "--commit", "abc123"}
	if _, err := runCLI(t, gate...); err == nil || !strings.Contains(err.Error(), "--from-contract") {
		t.Fatal("gate requires an independent deployment baseline", err)
	}
	if _, err := runCLI(t, append(gate, "--initial-interface", "public")...); err == nil {
		t.Fatal("treated an updated interface as new")
	}
	gate = append(gate, "--from-contract", deployed)
	if signed {
		gate = append(gate, "--trusted-key", "checkout=public.pem", "--report", "result.txt", "--junit-test", "billing#invoice")
		if out, err := runCLI(t, append(gate, "--require-consumer-commit", "checkout="+strings.Repeat("c", 40))...); err == nil || !strings.Contains(err.Error(), "does not cover consumer commit") {
			t.Fatal(out, err)
		}
		gate = append(gate, "--require-consumer-commit", "checkout="+strings.Repeat("a", 40))
		if out, err := runCLI(t, append(gate, "--junit-test", "billing#missing")...); err == nil {
			t.Fatal(out)
		}
	}
	if text := cli(gate...); !strings.Contains(text, "Current") {
		t.Fatal(text)
	}
	if text := cli(append(gate, "--require-agreement", dep.ID+"="+agreement.SHA256)...); !strings.Contains(text, agreement.SHA256) {
		t.Fatal(text)
	}
	if _, err := runCLI(t, append(gate, "--require-agreement", dep.ID+"="+strings.Repeat("0", 64))...); !agreementErrorCode(err, "AGREEMENT_CHANGED") {
		t.Fatal(err)
	}
	if text := cli(append(gate, "-f", "json")...); !strings.Contains(text, `"deployment_baselines_checked": true`) {
		t.Fatal(text)
	}
	if _, err := runCLI(t, append(gate, "--from-contract", id)...); err == nil {
		t.Fatal("accepted target as its own deployed baseline")
	}
	for _, extra := range [][]string{{"--environment", "staging"}, {"--environment", ""}, {"--service", "checkout"}, {"--sha256", "untrusted"}, {"--require-authenticated"}, {"--consumer", "other"}, {"--contract", ".."}} {
		if out, err := runCLI(t, append(gate, extra...)...); err == nil {
			t.Fatal(extra, out)
		}
	}
	if text := cli(append(gate, "--freeze-callers", "-f", "json")...); !strings.Contains(text, `"new_links": 0`) {
		t.Fatal(text)
	}
	// Same consumer and operation, stronger evidence. A new link on this
	// compatible change still clears the regular gate.
	if err := st.CreateService(ctx, &domain.Service{ID: "mobile", Name: "mobile"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"checkout", "mobile"} {
		if err := st.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: "shop", ConsumerServiceID: id, OperationKey: "Query.order", Source: domain.SourceStatic}); err != nil {
			t.Fatal(err)
		}
		if id == "checkout" {
			cli(append(gate, "--freeze-callers")...)
		}
	}
	if text := cli(append(gate, "-f", "json")...); !strings.Contains(text, `"new_links": 1`) || !strings.Contains(text, `"consumer_id": "mobile"`) {
		t.Fatal(text)
	}
	if out, err := runCLI(t, append(gate, "--freeze-callers")...); err == nil || !strings.Contains(err.Error(), "mobile") || !strings.Contains(err.Error(), "Query.order") {
		t.Fatal(out, err)
	}
	// A later publication on the same interface must stop deployment.
	spec("type Query { order(currency: String): String stock: ID }")
	cli(append([]string{"publish"}, input...)...)
	spec("type Query { order(currency: String): String }")
	gate = append(gate, "-f", "json")
	if out, err := runCLI(t, gate...); !errors.Is(err, ErrReviewRequired) || !strings.Contains(out, "superseded") {
		t.Fatal(out, err)
	}
	// Verification must be independent of the running server.
	srv.Close()
	if out, err := runCLI(t, gate...); err == nil || len(out) != 0 {
		t.Fatal("passed without the server", out, err)
	}
	save := func(body string) {
		t.Helper()
		if err := os.WriteFile("receipt.json", []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save(raw)
	verify := []string{"release", "verify", "--file", "receipt.json", "--contract", id, "--sha256", r.SHA256, "--require-baseline", "--consumer", "checkout", "--commit", "abc123", "--spec", "shop.graphql"}
	cli(verify...)
	cli(append(verify, "--from-contract", deployed)...)
	if signed {
		verify = append(verify, "--trusted-key", "checkout=public.pem", "--report", "result.txt")
		cli(verify...)
		verify = append(verify, "--require-consumer-commit", "checkout="+strings.Repeat("a", 40), "--require-consumer-commit", "checkout="+strings.Repeat("b", 64))
		if out, err := runCLI(t, append(verify, "--require-consumer-commit", "checkout="+strings.Repeat("c", 40))...); err == nil {
			t.Fatal(out)
		}
		cli(append(verify, "--junit-test", "billing#invoice")...)
		if out, err := runCLI(t, append(verify, "--junit-test", "billing#other")...); err == nil {
			t.Fatal(out)
		}
	}
	reject := func(extra ...string) {
		t.Helper()
		if out, err := runCLI(t, append(verify, extra...)...); err == nil {
			t.Fatal("unexpected verification", out)
		}
	}
	reject("--consumer", "control")
	reject("--from-contract", "")
	reject("--from-contract", id)
	reject("--from-contract", deployed, "--from-contract", deployed)
	reject("--contract", "other")
	reject("--sha256", strings.Repeat("0", 64))
	reject("--require-authenticated")
	reject("--commit", "different")
	reject("--commit", "")
	if signed {
		reject("--trusted-key", "other=public.pem", "--report", "result.txt")
		reject("--trusted-key", "checkout=private.pem")
		reject("--report", "result.txt")
		if err := os.WriteFile("result.txt", []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
		reject()
		verify = verify[:len(verify)-4]
	}
	for _, altered := range []string{
		proposal, strings.Replace(raw, "approved", "overridden", 1),
		strings.Replace(raw, "{", `{"unknown":true,`, 1),
		strings.Replace(raw, "{", `{"id":"other",`, 1),
		raw + "{}", raw[:len(raw)/2],
	} {
		save(altered)
		reject()
	}
	save(raw)
	spec("type Query { order: String }")
	reject()
}

func TestReleaseConditionAgainstOlderServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	t.Setenv("TESSERA_API_KEY", "")
	_, err := runCLI(t, "dependency", "condition", "dep", "--trigger", "operation_change", "--if-updated-at", "2026-01-01T00:00:00Z", "--server", srv.URL)
	var problem *commandError
	if !errors.As(err, &problem) || problem.Code != "RELEASE_CONDITION_UNAVAILABLE" {
		t.Fatalf("upgrade guidance: %v", err)
	}
	cmd := NewRootCmd()
	cmd.SetContext(t.Context())
	err = checkLiveRelease(cmd, srv.URL, "", coordinator.ReleasePolicy{ContractID: "id"}, &coordinator.ReleaseReceipt{}, "json", checkedBuilds{}, callerPolicy{})
	if !errors.As(err, &problem) || problem.Code != "RELEASE_STATUS_UNAVAILABLE" {
		t.Fatalf("missing release-status endpoint: %v", err)
	}
	if err := checkCallerFreeze(nil); !errors.As(err, &problem) || problem.Code != "CALLER_COMPARISON_MISSING" {
		t.Fatal("caller freeze accepted an old server", err)
	}
	if err := checkCallerFreeze(&coordinator.CallerChanges{}); !errors.As(err, &problem) || problem.Code != "CALLER_COMPARISON_MISSING" {
		t.Fatal("accepted a comparison limited to previous operations", err)
	}
}

func TestCallerConditionPolicy(t *testing.T) {
	p := callerPolicy{conditions: true}
	for _, c := range []*coordinator.CallerChanges{nil, {}, {IncludesAdditions: true, Agreements: &coordinator.CallerAgreements{}}, {IncludesAdditions: true, CurrentLinks: 1, Agreements: &coordinator.CallerAgreements{Declared: 1}}, {IncludesAdditions: true, CurrentLinks: 2, Agreements: &coordinator.CallerAgreements{Declared: 2, Conditioned: 1}}} {
		if err := p.check(c); err == nil {
			t.Fatalf("accepted missing conditions %+v", c)
		}
	}
}

func TestDependencyUsageErrors(t *testing.T) {
	t.Setenv("TESSERA_URL", "http://127.0.0.1:1")
	for _, args := range [][]string{{"list"}, {"declare", "--operation", "*"}, {"condition", "id", "--trigger", "off"}, {"condition", "..", "--if-updated-at", "2026-01-01T00:00:00Z", "--trigger", "operation_change"}, {"condition", "id", "--trigger", "other"}} {
		if _, err := runCLI(t, append([]string{"dependency"}, args...)...); err == nil || strings.Contains(err.Error(), "http://") {
			t.Fatalf("missing local validation %v %v", args, err)
		}
	}
}

func TestRequireBreakingCallers(t *testing.T) {
	p := callerPolicy{breaking: true}
	changes := &coordinator.CallerChanges{CurrentLinks: 1, IncludesAdditions: true, Agreements: &coordinator.CallerAgreements{Declared: 1, Conditioned: 1}}
	if p.check(nil) == nil || p.check(changes) == nil {
		t.Fatal("missing live coverage accepted")
	}
	c := &coordinator.BreakingCoverage{Operations: 2, WithoutCaller: 1, Example: &coordinator.CallerGap{Interface: "api", Operation: "GET /tax", Code: "ENDPOINT_REMOVED"}}
	changes.BreakingCoverage = c
	if err := p.check(changes); err == nil || !strings.Contains(err.Error(), "GET /tax") {
		t.Fatal(err)
	}
	if err := (callerPolicy{}).check(changes); err != nil {
		t.Fatal(err)
	}
	c.WithoutCaller = 0
	c.Example = nil
	c.Unscoped = 1
	if p.check(changes) == nil {
		t.Fatal("unscoped break accepted")
	}
	c.Unscoped = 0
	changes.CurrentLinks = 2
	if err := p.check(changes); err != nil {
		t.Fatal(err)
	}
	c.Operations = 0
	if err := p.check(changes); err != nil {
		t.Fatal(err)
	}
}

func TestRequireBreakingTraces(t *testing.T) {
	p := callerPolicy{traces: true}
	c := &coordinator.BreakingCoverage{Operations: 1}
	changes := &coordinator.CallerChanges{BreakingCoverage: c}
	if p.check(nil) == nil || p.check(changes) == nil {
		t.Fatal("old or missing comparison accepted")
	}
	for _, count := range []int{-1, 0, 2} {
		c.TraceLinked = &count
		if p.check(changes) == nil {
			t.Fatal("incomplete coverage accepted", count)
		}
	}
	one := 1
	c.TraceLinked = &one
	c.WithUnconfirmed = 1
	if err := p.check(changes); err != nil {
		t.Fatal(err)
	}
	c.Unscoped = 1
	if p.check(changes) == nil {
		t.Fatal("unknown scope accepted")
	}
	c.Unscoped = 0
	c.WithoutCaller = 1
	if p.check(changes) == nil {
		t.Fatal("inconsistent caller count accepted")
	}
	if err := (callerPolicy{}).check(changes); err != nil {
		t.Fatal(err)
	}
	zero := 0
	changes.BreakingCoverage = &coordinator.BreakingCoverage{TraceLinked: &zero}
	if err := p.check(changes); err != nil {
		t.Fatal(err)
	}
}
