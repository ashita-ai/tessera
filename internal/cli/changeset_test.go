package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func runChangeSet(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return runCLI(t, append([]string{"changeset"}, args...)...)
}

func TestChangeSetReviewLifecycle(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := newEngineRegistry()
	coord := coordinator.New(st, reg, nil, false)
	if err := SeedDemo(ctx, st, coord); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, st, reg, coord, nil, nil, nil, nil))
	defer server.Close()
	t.Setenv("TESSERA_URL", server.URL+"/")
	run := func(args ...string) string {
		t.Helper()
		out, err := runChangeSet(t, args...)
		if err != nil {
			t.Fatalf("%v failed: %v", args, err)
		}
		return out
	}
	contains := func(out string, want ...string) {
		t.Helper()
		for _, field := range want {
			if !strings.Contains(out, field) {
				t.Fatalf("expected %q in output:\n%s", field, out)
			}
		}
	}

	var page struct {
		ChangeSets []domain.ChangeSet `json:"changesets"`
	}
	if err := json.Unmarshal([]byte(run("--format", "json", "list", "pending")), &page); err != nil || len(page.ChangeSets) != 1 {
		t.Fatalf("invalid pending list: %v %+v", err, page)
	}
	cs := page.ChangeSets[0]
	// Follow the hint exactly as a user would from a random-port demo.
	t.Setenv("TESSERA_URL", "http://127.0.0.1:0")
	hint := "tessera changeset show " + cs.ID + " --server " + server.URL
	list := run("--server", server.URL+"/", "list", "--limit", "1", "--api-key", "test-private-key")
	contains(list, hint+"\n", "--offset 1 --limit 1 --server "+server.URL)
	if strings.Contains(list, "test-private-key") {
		t.Fatal("API key leaked into the follow-up command")
	}
	_, follow, _ := strings.Cut(list, "Inspect the first proposal with tessera changeset ")
	follow, _, _ = strings.Cut(follow, "\n")
	contains(run(strings.Fields(follow)...), "billing-svc", "--consumer "+cs.AffectedServices[0].ServiceID+" --response RESPONSE --if-response none --server "+server.URL)
	contains(run("list", "--query", "no-such-consumer", "--server", server.URL), "tessera changeset list --server "+server.URL)
	t.Setenv("TESSERA_URL", server.URL+"/")
	contains(run("list", "--limit", "1"), cs.ID, "orders-api", "--offset 1")
	contains(run("list", "--offset", "1"), "No pending")
	contains(run("list", "-q", "billing-svc"), cs.ID)
	contains(run("list", "--query", "no-such-consumer"), "No pending")
	if out, err := runChangeSet(t, "refresh", cs.ID); err == nil || !strings.Contains(err.Error(), "CHANGESET_CURRENT") || out != "" {
		t.Fatalf("current proposal refreshed: %q %v", out, err)
	}
	if len(cs.AffectedServices) != 1 || len(cs.AffectedServices[0].MigrationSteps) == 0 {
		t.Fatalf("missing migration plan: %+v", cs)
	}
	step := cs.AffectedServices[0].MigrationSteps[0]
	billing := cs.AffectedServices[0].ServiceID
	inbox := run("inbox", "--consumer", billing, "--server", server.URL, "--api-key", "private-test-key")
	contains(inbox, "required", "none", "tessera changeset show "+cs.ID+" --consumer "+billing+" --server "+server.URL)
	if strings.Contains(inbox, "private-test-key") {
		t.Fatal("secret in command hint")
	}
	contains(run("inbox", "--consumer", cs.ServiceID), "No pending assignments")
	contains(run("show", cs.ID, "--consumer", billing), "[required]", "currency", "--if-response none", "publish these contracts immediately")
	contains(run("show", cs.ID), "billing-svc", "no response", "currency", step.InterfaceName, step.Code, step.Action, "changeset ack")
	const deadline = "2027-04-30T09:30:00Z"
	contains(run("ack", cs.ID, "--consumer", "billing-svc", "--response", "migrating", "--actor", "Ann", "--deadline", deadline, "--notes", "Updating invoice generation"), "migrating", "pending")
	contains(run("show", cs.ID), deadline, "migrating by Ann", "Updating invoice generation")
	contains(run("inbox", "--consumer", billing), "migrating")
	var review coordinator.ConsumerReview
	if err := json.Unmarshal([]byte(run("show", cs.ID, "--consumer", billing, "-f", "json")), &review); err != nil || review.Response != domain.AckMigrating || review.PreviousID == "" || review.PreviousID == "none" {
		t.Fatal(review, err)
	}
	contains(run("show", cs.ID, "--consumer", billing), deadline, "--if-response "+review.PreviousID)

	// The checkout service now depends on a second operation affected by the proposal.
	checkout, err := st.GetServiceByName(ctx, "checkout-svc", "production")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertDependency(ctx, &domain.ServiceDependency{
		ProducerServiceID: cs.ServiceID, ConsumerServiceID: checkout.ID,
		OperationKey: "GET /orders/legacy-export", Source: domain.SourceDeclared,
	}); err != nil {
		t.Fatal(err)
	}
	conflict := run("show", cs.ID)
	scoped := run("show", cs.ID, "--consumer", billing)
	contains(scoped, "CHANGESET_IMPACT_CHANGED", "refresh")
	if strings.Contains(scoped, "--if-response") {
		t.Fatalf("stale response instructions: %s", scoped)
	}
	contains(conflict, "CHANGESET_IMPACT_CHANGED", "[added] checkout-svc", "GET /orders/legacy-export", "Original review", "changeset refresh "+cs.ID)
	if strings.Contains(conflict, "changeset ack") {
		t.Fatalf("suggested ack on stale review: %s", conflict)
	}
	var replacement coordinator.Review
	if err := json.Unmarshal([]byte(run("refresh", cs.ID, "--actor", "Sam", "-f", "json")), &replacement); err != nil {
		t.Fatal(err)
	}
	id := replacement.ChangeSet.ID
	if id == "" || id == cs.ID || replacement.ChangeSet.Status != domain.ChangeSetPending {
		t.Fatalf("bad replacement: %+v", replacement)
	}
	detail := run("show", id)
	contains(detail, "billing-svc", "checkout-svc", "GET /orders/legacy-export", "Previous review", "tessera changeset show "+cs.ID)
	contains(run("show", cs.ID), "Replacement review", "tessera changeset show "+id, "migrating by Ann")
	if strings.Count(detail, "no response") != 2 || strings.Contains(detail, "by Ann") {
		t.Fatal("previous response incorrectly carried forward")
	}
	contains(detail, "--if-response none")
	contains(run("ack", id, "--consumer", checkout.ID, "--response", "blocked", "--if-response", "none"), "blocked", "pending")
	var blocked coordinator.Review
	if err := json.Unmarshal([]byte(run("show", id, "-f", "json")), &blocked); err != nil || len(blocked.Acknowledgments) != 1 {
		t.Fatalf("expected one acknowledgment: %+v %v", blocked, err)
	}
	prior := blocked.Acknowledgments[0].ID
	contains(run("show", id), "--if-response "+prior)
	contains(run("ack", id, "--consumer", "billing-svc", "--response", "approved"), "approved", "pending")
	if _, err := runChangeSet(t, "ack", id, "--consumer", checkout.ID, "--response", "approved", "--if-response", "none"); err == nil || !strings.Contains(err.Error(), "response changed") {
		t.Fatalf("stale response should not publish: %v", err)
	}
	out := run("ack", id, "--consumer", checkout.ID, "--response", "approved", "--if-response", prior, "-f", "json")
	var published struct {
		ChangeSet domain.ChangeSet  `json:"changeset"`
		Contracts []domain.Contract `json:"published_contracts"`
	}
	if err := json.Unmarshal([]byte(out), &published); err != nil || published.ChangeSet.Status != domain.ChangeSetPublished || len(published.Contracts) != 1 {
		t.Fatalf("invalid response after approval: %v %s", err, out)
	}
	contains(run("list"), "No pending")
	contains(run("show", id), "[published]", "approved")
	contains(run("show", cs.ID), "[withdrawn]", "migrating by Ann")
}

func TestChangeSetValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
	}))
	defer server.Close()
	t.Setenv("TESSERA_URL", server.URL)
	for _, tc := range []struct{ args, want string }{
		{"show", "ID"},
		{"ack id --response approved", "--consumer"},
		{"ack id --consumer billing --response approve", "--response"},
		{"ack id --consumer billing --response ready", "--if-response"},
		{"finalize id", "--if-review"},
		{"finalize id --if-review typo", "--if-review"},
		{"inbox", "--consumer"},
		{"inbox --consumer ..", "--consumer"},
		{"inbox --consumer billing --limit 201", "--limit"},
		{"ack id --consumer billing --response migrating --deadline tomorrow", "RFC3339"},
		{"ack id --consumer billing --response approved --format unknown", "--format"},
		{"refresh ..", "ID"},
		{"list --limit 0", "--limit"},
	} {
		if out, err := runChangeSet(t, strings.Fields(tc.args)...); err == nil || !strings.Contains(err.Error(), tc.want) || out != "" {
			t.Errorf("invalid command %q: %q %v", tc.args, out, err)
		}
	}
}

func TestChangeSetStaleAndAuth(t *testing.T) {
	t.Setenv("TESSERA_API_KEY", "env-key")
	t.Setenv("TESSERA_URL", "http://not-used.invalid")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "override" || r.URL.Path != "/api/v1/changesets/stale" {
			t.Error("unexpected credentials or path")
		}
		w.Write([]byte(`{"changeset":{"id":"stale","status":"pending"},"conflict":{"code":"CHANGESET_STALE","message":"Merge and resubmit."}}`))
	}))
	defer srv.Close()
	out, err := runChangeSet(t, "--server", srv.URL, "show", "stale", "--api-key", "override")
	if err != nil || !strings.Contains(out, "Merge and resubmit.") || strings.Contains(out, "changeset refresh") || strings.Contains(out, "changeset ack") {
		t.Fatalf("bad stale guidance: %s %v", out, err)
	}
	if out, err := runChangeSet(t, "ack", "--help"); err != nil || strings.Contains(out, "env-key") {
		t.Fatalf("help exposed API key or returned error: %v", err)
	}
}

func TestServerJSONProtectsAPIKeyOnRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected cross-origin request")
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "env-key" {
			t.Error("missing API key")
		}
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	t.Setenv("TESSERA_API_KEY", "env-key")
	if _, err := runChangeSet(t, "list", "--server", srv.URL); err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("expected redirect error, got %v", err)
	}
}

func TestChangeSetUnknownCallers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"changeset":{"id":"draft","status":"pending","affected_services":[{"service_name":"billing","blocking":true}]},"coverage_gaps":["GET /invoices/{id}", "Query.invoice"]}`))
	}))
	defer srv.Close()
	out, err := runChangeSet(t, "show", "draft", "--server", srv.URL)
	if err != nil || !strings.Contains(out, "GET /invoices/{id}") || !strings.Contains(out, "Query.invoice") || !strings.Contains(out, "Add the missing dependencies") || strings.Contains(out, "The last required approval publishes") {
		t.Fatalf("unknown callers hidden or approval advice misleading: %v %s", err, out)
	}
}

func TestReviewInstructionPrioritizesUsage(t *testing.T) {
	steps := []domain.MigrationStep{
		{Operation: "GET /books", Action: "Update the book list.", CallSite: "ui/cart.ts:5"},
		{Operation: "GET /books/{id}", Action: "Migrate book details.", NeedsUsageCheck: true},
	}
	consumers := []domain.AffectedService{{ServiceName: "cart", MigrationSteps: steps}}
	for _, markdown := range []bool{true, false} {
		var out strings.Builder
		printMigrationActions(&out, consumers, markdown)
		s := out.String()
		if !strings.Contains(s, "ui/cart.ts:5") || strings.Count(s, "Verify usage") != 1 || !strings.Contains(s, "Migrate book details.") {
			t.Fatalf("lost review evidence: %s", s)
		}
	}
}

func TestServerHintsAndHelp(t *testing.T) {
	t.Setenv("TESSERA_URL", "https://example.invalid/private?key=test-only")
	t.Setenv("TESSERA_API_KEY", "private-key")
	for _, args := range [][]string{{"changeset", "list"}, {"scan"}, {"check"}, {"publish"}, {"map"}, {"discover", "k8s"}, {"discover", "docker"}} {
		help, err := runCLI(t, append(args, "--help")...)
		if err != nil || !strings.Contains(help, "--server") || strings.Contains(help, "private") || strings.Contains(help, "test-only") {
			t.Errorf("%v: unexpected server help, err=%v", args, err)
		}
	}
	for server, want := range map[string]string{
		"http://127.0.0.1:5555/":                 " --server http://127.0.0.1:5555",
		"https://example.invalid/api/":           " --server https://example.invalid/api",
		"http://[::1]:9440":                      " --server 'http://[::1]:9440'",
		"https://user:test-only@example.invalid": " --server SERVER_URL",
		"https://example.invalid/?key=test-only": " --server SERVER_URL",
		"https://example.invalid/#private":       " --server SERVER_URL",
		"https://example.invalid/a b":            " --server SERVER_URL",
	} {
		out, err := runChangeSet(t, "withdraw", "pending", "--server", server)
		if out != "" || err == nil || !strings.HasSuffix(err.Error(), "tessera changeset show pending"+want) {
			t.Errorf("expected reminder ending in %q, got %q / %v", want, out, err)
		}
	}
}

func TestReviewHintsKeepFreeFormIDsOutOfCommands(t *testing.T) {
	var out strings.Builder
	printChangeSet(&out, coordinator.Review{
		ChangeSet:              &domain.ChangeSet{ID: "legacy review", Status: domain.ChangeSetPending, AffectedServices: []domain.AffectedService{{ServiceID: "legacy service", ServiceName: "billing"}}},
		ReplacementChangeSetID: "review | invalid",
		Acknowledgments:        []domain.Acknowledgment{{ConsumerServiceID: "legacy service", ID: "response | invalid"}},
	}, "")
	text := out.String()
	if !strings.Contains(text, "tessera changeset ack CHANGESET_ID --consumer SERVICE_ID --response RESPONSE --if-response RESPONSE_ID") || !strings.Contains(text, "tessera changeset show CHANGESET_ID") {
		t.Fatal(text)
	}
}
