package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

// Exercise the first real project flow with a server and no demo data.
func TestCLIProjectReviewAndWithdrawal(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := newEngineRegistry()
	coord := coordinator.New(st, reg, nil, false)
	srv := httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, st, reg, coord, nil, nil, nil, nil))
	defer srv.Close()
	t.Setenv("TESSERA_URL", srv.URL)

	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := runCLI(t, args...)
		if err != nil {
			t.Fatalf("%v failed: %v\n%s", args, err, out)
		}
		return out
	}
	if out := run("scan"); !strings.Contains(out, "No services found") {
		t.Fatal(out)
	}
	// A same-named production service must never receive this staging draft.
	if err := st.CreateTeam(ctx, &domain.Team{ID: "sales", Name: "sales"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateService(ctx, &domain.Service{ID: "prod", Name: "orders", OwnerTeamID: "sales", Environment: "production"}); err != nil {
		t.Fatal(err)
	}
	write("tessera.yml", "service: orders\nenvironment: staging\ninterfaces:\n  - spec: api.graphql\n")
	write("api.graphql", "type Query { currency: String id: ID }")
	if err := os.Mkdir("billing", 0700); err != nil {
		t.Fatal(err)
	}
	write("billing/tessera.yaml", "service: billing\ndependencies:\n  - service: orders\n    operations: [Query.currency]\n")
	if out := run("scan"); !strings.Contains(out, "tessera explore .") || !strings.Contains(out, "tessera serve --scan") || !strings.Contains(out, "api.graphql") {
		t.Fatal(out)
	}
	if out := run("scan", "--import"); !strings.Contains(out, "1 contract(s) published") {
		t.Fatal(out)
	}
	write("api.graphql", "type Query { id: ID }")
	out, err := runCLI(t, "check", "-f", "markdown")
	if !errors.Is(err, ErrBreaking) || !strings.Contains(out, "billing") || !strings.Contains(out, "Consumer migration steps") {
		t.Fatalf("check failed to flag the consumer: %v %s", err, out)
	}
	if out := run("changeset", "list"); !strings.Contains(out, "No pending") {
		t.Fatalf("dry run wrote proposal: %s", out)
	}
	raw, err := runCLI(t, "check", "-f", "json")
	var verdict coordinator.CheckResult
	if !errors.Is(err, ErrBreaking) || json.Unmarshal([]byte(raw), &verdict) != nil || verdict.CheckToken == "" {
		t.Fatalf("missing checked publication token: %v %s", err, raw)
	}
	write("api.graphql", "type Query { id: ID amount: Int }")
	if _, err := runCLI(t, "publish", "--check-token", verdict.CheckToken); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("published after editing checked input: %v", err)
	}
	write("api.graphql", "type Query { id: ID }")
	var result coordinator.PublishResult
	if err := json.Unmarshal([]byte(run("publish", "--check-token", verdict.CheckToken, "-f", "json")), &result); err != nil || result.Action != "proposal_created" || result.ChangeSet == nil {
		t.Fatalf("publish: %+v %v", result, err)
	}
	id := result.ChangeSet.ID
	if out := run("publish"); !strings.Contains(out, "changeset show "+id) {
		t.Fatalf("repeated request did not point to the same review: %s", out)
	}
	write("api.graphql", "type Query { currency: String id: ID amount: Int }")
	if out := run("publish"); !strings.Contains(out, "published") {
		t.Fatalf("compatible publication failed: %s", out)
	}
	if prod, err := st.ListInterfacesByService(ctx, "prod"); err != nil || len(prod) > 0 {
		t.Fatalf("staging publication reached production: %+v %v", prod, err)
	}
	detail := run("changeset", "show", id)
	for _, expected := range []string{"CHANGESET_STALE", "[baseline] api", "amount", "changeset withdraw " + id + " --confirm"} {
		if !strings.Contains(detail, expected) {
			t.Fatalf("missing %q in stale review: %s", expected, detail)
		}
	}
	if out, err := runChangeSet(t, "withdraw", id); err == nil || !strings.Contains(err.Error(), "--confirm") || out != "" {
		t.Fatalf("missing confirmation allowed: %v %s", err, out)
	}
	if out := run("changeset", "withdraw", id, "--actor", "Sam", "--confirm"); !strings.Contains(out, "Withdrew ChangeSet "+id) {
		t.Fatal(out)
	}
	if out := run("changeset", "show", id); !strings.Contains(out, "[withdrawn]") || strings.Contains(out, "CHANGESET_STALE") {
		t.Fatal(out)
	}
	events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id, Action: "changeset.withdrawn"})
	if err != nil || len(events) != 1 || events[0].Actor != "Sam" {
		t.Fatalf("missing withdrawal audit: %v %+v", err, events)
	}
	if _, err := runChangeSet(t, "withdraw", id, "--confirm"); err == nil || !strings.Contains(err.Error(), "CHANGESET_NOT_PENDING") {
		t.Fatalf("duplicate withdrawal accepted: %v", err)
	}
	// A scan that imports a breaking edit should identify the pending work.
	write("api.graphql", "type Query { id: ID amount: Int }")
	if out := run("scan", "--import"); !strings.Contains(out, "tessera changeset list") {
		t.Fatalf("missing review guidance: %s", out)
	}
	var pending struct {
		ChangeSets []domain.ChangeSet `json:"changesets"`
	}
	if err := json.Unmarshal([]byte(run("changeset", "list", "-f", "json")), &pending); err != nil || len(pending.ChangeSets) != 1 {
		t.Fatalf("unexpected proposals: %v %+v", err, pending)
	}
	var withdrawn domain.ChangeSet
	if err := json.Unmarshal([]byte(run("changeset", "withdraw", pending.ChangeSets[0].ID, "--confirm", "-f", "json")), &withdrawn); err != nil || withdrawn.Status != domain.ChangeSetWithdrawn {
		t.Fatalf("withdraw JSON: %v %+v", err, withdrawn)
	}
}

func TestCLIValidatesBeforeSubmission(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
	}))
	defer srv.Close()
	t.Setenv("TESSERA_URL", srv.URL)
	for _, tc := range []struct{ args, want string }{
		{"publish --format toml", "--format"},
		{"scan --import -f yaml", "--format"},
		{"publish --manifest tessera.yaml --spec foo.proto", "spec"},
		{"publish --interface api", "--spec"},
		{"publish --force", "--force-reason"},
		{"publish --check-token=", "--check-token"},
		{"publish --check-token invalid", "--check-token"},
		{"check --spec file", "--service"},
		{"check --spec first --spec second", "only once"},
		{"publish --spec first --spec second", "only once"},
		{"check --manifest first --manifest second", "only once"},
		{"publish --manifest first --manifest second", "only once"},
		{"publish --head HEAD", "explicit"},
		{"changeset withdraw obsolete --confirm=false", "--confirm"},
	} {
		if out, err := runCLI(t, strings.Fields(tc.args)...); err == nil || !strings.Contains(err.Error(), tc.want) || out != "" {
			t.Errorf("invalid command %q: %v %s", tc.args, err, out)
		}
	}
}

func TestCLIChangeSetSearch(t *testing.T) {
	const query = "cart & orders / id"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("q") != query || q.Get("status") != "pending" || q.Get("offset") != "2" || q.Get("limit") != "1" || len(q) != 4 {
			t.Errorf("bad search query %s", r.URL.RawQuery)
		}
		w.Write([]byte(`{"changesets":[{"id":"abc","title":"Example proposal"}]}`))
	}))
	defer srv.Close()
	out, err := runChangeSet(t, "list", "--query", query, "--limit", "1", "--offset", "2", "--server", srv.URL)
	if err != nil || !strings.Contains(out, "--offset 3 --limit 1 --query '"+query+"'") {
		t.Fatalf("pagination lost search: %v %s", err, out)
	}
}

func TestCLIEnvironmentSelection(t *testing.T) {
	t.Chdir(t.TempDir())
	const manifest = "service: orders\nenvironment: staging\ninterfaces:\n  - spec: api.graphql\n"
	if err := os.WriteFile("tessera.yaml", []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("api.graphql", []byte("type Query { id: ID }"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		commands    []string
		environment string
	}{
		{[]string{"check"}, "staging"},
		{[]string{"publish"}, "staging"},
		{[]string{"publish", "--environment", "preview & qa"}, "preview & qa"},
		{[]string{"check", "--spec", "api.graphql", "--service", "orders", "--environment", "qa"}, "qa"},
		{[]string{"changeset", "ack", "proposal", "--consumer", "billing", "--response", "blocked", "--environment", "qa"}, "qa"},
	} {
		t.Run(strings.Join(tc.commands, " "), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("environment") != tc.environment {
					t.Errorf("expected %s for request %s", tc.environment, r.URL)
				}
				w.Write([]byte(`{"safe_to_ship":true,"changeset":{"id":"proposal","status":"pending"},"interfaces":[{"name":"api","protocol":"graphql"}]}`))
			}))
			defer srv.Close()
			t.Setenv("TESSERA_URL", srv.URL)
			if _, err := runCLI(t, tc.commands...); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCheckRequiresRealBaseline(t *testing.T) {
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
	service := &domain.Service{Name: "books"}
	if err = st.CreateService(ctx, service); err != nil {
		t.Fatal(err)
	}
	const spec = "type Query { isbn: ID! }"
	if err = os.WriteFile("api.graphql", []byte(spec), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(extra ...string) (string, error) {
		return runCLI(t, append([]string{"check", "--spec", "api.graphql", "--service", "books", "--interface", "catalog"}, extra...)...)
	}
	out, err := check()
	if err != nil || !strings.Contains(out, "[INITIAL]") || !strings.Contains(out, "No active baseline") || strings.Contains(out, "Compatible update") {
		t.Fatalf("ambiguous initial result: %v %s", err, out)
	}
	out, err = check("--require-baseline", "--format", "json")
	var result coordinator.CheckResult
	if !errors.Is(err, ErrMissingBaseline) || json.Unmarshal([]byte(out), &result) != nil || result.SafeToShip || result.RequiresProposal || len(result.MissingBaselines) != 1 || result.MissingBaselines[0] != "catalog" {
		t.Fatalf("incorrect gate: %v %s", err, out)
	}
	if out, err = check("--require-baseline", "--format", "markdown"); !errors.Is(err, ErrMissingBaseline) || !strings.Contains(out, "Active baseline required") {
		t.Fatalf("missing markdown instructions: %v %s", err, out)
	}
	if ifaces, err := st.ListInterfacesByService(ctx, service.ID); err != nil || len(ifaces) != 0 {
		t.Fatalf("dry run modified service: %v %+v", err, ifaces)
	}
	if _, err = c.Publish(ctx, coordinator.PublishInput{ServiceID: service.ID, Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "catalog", Protocol: domain.ProtocolGraphQL, RawSpec: spec}}}); err != nil {
		t.Fatal(err)
	}
	if out, err = check("--require-baseline"); err != nil || !strings.Contains(out, "[PASS]") {
		t.Fatalf("valid baseline blocked: %v %s", err, out)
	}
}

func TestRequireBaselinePartialResponse(t *testing.T) {
	submitted := []coordinator.InterfaceSubmission{{InterfaceName: "api"}, {InterfaceName: "admin"}}
	res := coordinator.CheckResult{SafeToShip: true, Changes: []domain.InterfaceChange{{InterfaceName: "api", CurrentVersion: "1.2.0"}}}
	if !enforceBaselines(&res, submitted) || res.SafeToShip || len(res.MissingBaselines) != 1 || res.MissingBaselines[0] != "admin" {
		t.Fatalf("partial response allowed: %+v", res)
	}
}

func TestCheckedPublishRequiresServerSupport(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("api.graphql", []byte("type Query { id: ID }"), 0600); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("a", 64)
	for _, supported := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/services/orders/check":
				result := coordinator.CheckResult{SafeToShip: true}
				if supported {
					result.CheckToken = token
				}
				json.NewEncoder(w).Encode(result)
			case "/api/v1/services/orders/publish":
				var in coordinator.PublishInput
				if !supported || json.NewDecoder(r.Body).Decode(&in) != nil || in.CheckToken != token ||
					in.SourceRef != "PR#42" || in.CommitSHA != "1234abcd" {
					t.Errorf("publish received without verified token: %+v", in)
				}
				w.Write([]byte(`{"action":"published"}`))
			default:
				t.Errorf("unexpected request %s", r.URL)
			}
		}))
		out, err := runCLI(t, "publish", "--server", srv.URL, "--service", "orders", "--spec", "api.graphql", "--interface", "api", "--check-token", token,
			"--ref", "PR#42", "--commit-sha", "1234abcd")
		srv.Close()
		if supported && (err != nil || !strings.Contains(out, "published")) {
			t.Fatalf("checked publish: %v %s", err, out)
		}
		if !supported && (err == nil || !strings.Contains(err.Error(), "does not support")) {
			t.Fatalf("unsupported server: %v %s", err, out)
		}
	}
}
