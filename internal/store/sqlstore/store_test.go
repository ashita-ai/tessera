package sqlstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func TestSQLStoreLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open sqlite memory: %v", err)
	}
	defer st.Close()

	if st.Dialect() != DialectSQLite {
		t.Fatalf("expected sqlite dialect, got %s", st.Dialect())
	}

	// Team
	team := &domain.Team{Name: "Platform Core", SlackChannel: "#platform"}
	if err := st.CreateTeam(ctx, team); err != nil {
		t.Fatalf("create team: %v", err)
	}
	if team.Slug != "platform-core" {
		t.Fatalf("expected slug platform-core, got %q", team.Slug)
	}

	// Duplicate team rejected
	if err := st.CreateTeam(ctx, &domain.Team{Name: "Platform Core"}); err == nil {
		t.Fatalf("expected duplicate team error")
	}

	// Services
	orders := &domain.Service{Name: "orders-api", OwnerTeamID: team.ID, Tier: domain.TierCritical}
	billing := &domain.Service{Name: "billing-svc", OwnerTeamID: team.ID}
	if err := st.CreateService(ctx, orders); err != nil {
		t.Fatalf("create orders service: %v", err)
	}
	if err := st.CreateService(ctx, billing); err != nil {
		t.Fatalf("create billing service: %v", err)
	}

	got, err := st.GetServiceByOTelName(ctx, "orders-api")
	if err != nil || got.ID != orders.ID {
		t.Fatalf("lookup by otel name failed: %v", err)
	}

	// Interface & Contract
	iface := &domain.ServiceInterface{
		ServiceID: orders.ID,
		Name:      "public-http",
		Protocol:  domain.ProtocolOpenAPI,
	}
	if err := st.CreateInterface(ctx, iface); err != nil {
		t.Fatalf("create interface: %v", err)
	}
	p99 := 250.0
	contract := &domain.Contract{
		InterfaceID:     iface.ID,
		ServiceID:       orders.ID,
		Version:         "1.0.0",
		Protocol:        domain.ProtocolOpenAPI,
		RawSpec:         "openapi: 3.0.3",
		SpecHash:        "abc123",
		Operations:      []domain.Operation{{Key: "GET /orders/{id}", Method: "GET", Path: "/orders/{id}"}},
		Guarantees:      &domain.ServiceGuarantees{LatencyP99Ms: &p99},
		PublishedByTeam: team.ID,
	}
	if err := st.CreateContract(ctx, contract); err != nil {
		t.Fatalf("create contract: %v", err)
	}
	active, err := st.GetActiveContract(ctx, iface.ID)
	if err != nil || active.Version != "1.0.0" || active.Guarantees == nil || *active.Guarantees.LatencyP99Ms != 250.0 {
		t.Fatalf("get active contract unexpected: %+v, err=%v", active, err)
	}

	// Dependency Upsert accumulates call counts
	for i := 0; i < 2; i++ {
		err := st.UpsertDependency(ctx, &domain.ServiceDependency{
			ConsumerServiceID: billing.ID,
			ProducerServiceID: orders.ID,
			OperationKey:      "GET /orders/{id}",
			Source:            domain.SourceOTLP,
			CallCount:         100,
			ErrorCount:        2,
			LatencyP99Ms:      42.5,
			Confidence:        0.95,
		})
		if err != nil {
			t.Fatalf("upsert dep %d: %v", i, err)
		}
	}
	deps, err := st.ListDependencies(ctx, billing.ID, orders.ID)
	if err != nil || len(deps) != 1 || deps[0].CallCount != 200 || deps[0].ErrorCount != 4 {
		t.Fatalf("unexpected deps: %+v err=%v", deps, err)
	}

	// Observed operations accumulate
	for i := 0; i < 3; i++ {
		if err := st.RecordObservedOperation(ctx, &domain.ObservedOperation{
			ServiceID:    orders.ID,
			Protocol:     domain.ProtocolOpenAPI,
			OperationKey: "GET /orders/{id}",
			CallCount:    50,
			LatencyP99Ms: 30,
		}); err != nil {
			t.Fatalf("record observed op: %v", err)
		}
	}
	obs, err := st.ListObservedOperations(ctx, orders.ID)
	if err != nil || len(obs) != 1 || obs[0].CallCount != 150 {
		t.Fatalf("unexpected observed ops: %+v err=%v", obs, err)
	}

	// ChangeSet & Ack
	cs := &domain.ChangeSet{
		ServiceID:        orders.ID,
		Title:            "Remove legacy field",
		ChangeType:       domain.ChangeMajor,
		ProposedByTeamID: team.ID,
		AffectedServices: []domain.AffectedService{{ServiceID: billing.ID, ServiceName: billing.Name, Blocking: true}},
	}
	if err := st.CreateChangeSet(ctx, cs); err != nil {
		t.Fatalf("create changeset: %v", err)
	}
	if err := st.UpsertAcknowledgment(ctx, &domain.Acknowledgment{
		ChangeSetID:       cs.ID,
		ConsumerServiceID: billing.ID,
		ConsumerTeamID:    team.ID,
		Response:          domain.AckApproved,
		Actor:             "alice",
	}); err != nil {
		t.Fatalf("upsert ack: %v", err)
	}
	acks, err := st.ListAcknowledgments(ctx, cs.ID)
	if err != nil || len(acks) != 1 || acks[0].Response != domain.AckApproved {
		t.Fatalf("unexpected acks: %+v err=%v", acks, err)
	}

	// ListServices filter
	svcs, err := st.ListServices(ctx, store.ServiceFilter{Query: "orders"})
	if err != nil || len(svcs) != 1 {
		t.Fatalf("expected 1 filtered service, got %d err=%v", len(svcs), err)
	}
}

func TestPostgresRebind(t *testing.T) {
	pg := &SQLStore{dialect: DialectPostgres}
	got := pg.rebind("SELECT * FROM t WHERE a = ? AND b = '?' AND c = ?")
	want := "SELECT * FROM t WHERE a = $1 AND b = '?' AND c = $2"
	if got != want {
		t.Fatalf("rebind got %q, want %q", got, want)
	}
}

func TestRepoCRUD(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open sqlite memory: %v", err)
	}
	defer st.Close()

	team := &domain.Team{Name: "Commerce Core", Slug: "commerce"}
	if err := st.CreateTeam(ctx, team); err != nil {
		t.Fatalf("create team: %v", err)
	}

	repo := &domain.Repo{
		Name:                "acme/commerce-platform",
		GitURL:              "https://github.com/acme/commerce-platform.git",
		OwnerTeamID:         team.ID,
		SpecPaths:           []string{"services/orders-api"},
		SyncEnabled:         true,
		PollIntervalSeconds: 180,
	}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatalf("create repo: %v", err)
	}
	if repo.ID == "" || repo.DefaultBranch != "main" {
		t.Fatalf("unexpected defaults: %+v", repo)
	}

	// Duplicate repo name rejected
	if err := st.CreateRepo(ctx, &domain.Repo{
		Name:        "acme/commerce-platform",
		GitURL:      "https://github.com/acme/other.git",
		OwnerTeamID: team.ID,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected conflict on duplicate repo name, got %v", err)
	}

	// GetRepo populates OwnerTeamName
	got, err := st.GetRepo(ctx, repo.ID)
	if err != nil {
		t.Fatalf("get repo: %v", err)
	}
	if got.OwnerTeamName != "Commerce Core" || !got.SyncEnabled || len(got.SpecPaths) != 1 {
		t.Fatalf("unexpected get repo: %+v", got)
	}

	// UpdateRepo with LastSyncSummary & LastSyncedAt
	syncedAt := time.Now().UTC().Truncate(time.Millisecond)
	got.LastSyncedAt = &syncedAt
	got.LastSyncedCommit = "deadbeef1234"
	got.LastSyncSummary = &domain.SyncReport{
		RepoID:               got.ID,
		RepoName:             got.Name,
		CommitSHA:            "deadbeef1234",
		ServicesDiscovered:   []string{"orders-api", "checkout-svc"},
		SpecsFound:           2,
		ContractsPublished:   2,
		DependenciesInferred: 1,
		SyncedAt:             syncedAt,
	}
	got.PollIntervalSeconds = 600
	if err := st.UpdateRepo(ctx, got); err != nil {
		t.Fatalf("update repo: %v", err)
	}

	list, err := st.ListRepos(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list repos: %d, err=%v", len(list), err)
	}
	if list[0].LastSyncSummary == nil || len(list[0].LastSyncSummary.ServicesDiscovered) != 2 || list[0].PollIntervalSeconds != 600 {
		t.Fatalf("unexpected updated repo: %+v", list[0])
	}

	// Soft-delete repo
	if err := st.DeleteRepo(ctx, repo.ID); err != nil {
		t.Fatalf("delete repo: %v", err)
	}
	if _, err := st.GetRepo(ctx, repo.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected not found after delete, got %v", err)
	}
	list, err = st.ListRepos(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("expected 0 repos after delete, got %d err=%v", len(list), err)
	}
}

func TestOptionalTeamServicesAndRepos(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open sqlite memory: %v", err)
	}
	defer st.Close()

	// Create a service and a database node with ZERO teams in the database!
	svc := &domain.Service{
		Name:     "payments-api",
		Kind:     domain.NodeService,
		Language: "go",
		RuntimeNeeds: &domain.RuntimeNeeds{
			EnvVars:        []string{"DATABASE_URL", "STRIPE_API_KEY"},
			Databases:      []string{"postgres"},
			ExternalAPIs:   []string{"stripe-api"},
			InferredOwners: []string{"Evan Volgas"},
			ExposedRoutes:  []string{"POST /charges"},
		},
	}
	if err := st.CreateService(ctx, svc); err != nil {
		t.Fatalf("create teamless service: %v", err)
	}
	dbNode := &domain.Service{
		Name: "postgres",
		Kind: domain.NodeDatabase,
	}
	if err := st.CreateService(ctx, dbNode); err != nil {
		t.Fatalf("create teamless database node: %v", err)
	}

	got, err := st.GetService(ctx, svc.ID)
	if err != nil {
		t.Fatalf("get teamless service: %v", err)
	}
	if got.OwnerTeamID != "" || got.OwnerTeamName != "" {
		t.Fatalf("expected empty team fields, got id=%q name=%q", got.OwnerTeamID, got.OwnerTeamName)
	}
	if got.Kind != domain.NodeService || got.Language != "go" || got.RuntimeNeeds == nil || len(got.RuntimeNeeds.Databases) != 1 {
		t.Fatalf("unexpected service metadata: %+v", got)
	}

	byName, err := st.GetServiceByName(ctx, "postgres", "production")
	if err != nil || byName.Kind != domain.NodeDatabase {
		t.Fatalf("expected postgres database node, got %+v err=%v", byName, err)
	}

	// Update RuntimeNeeds & Language
	got.Language = "typescript"
	got.RuntimeNeeds.Queues = []string{"kafka"}
	if err := st.UpdateService(ctx, got); err != nil {
		t.Fatalf("update teamless service: %v", err)
	}
	reloaded, err := st.GetServiceByOTelName(ctx, "payments-api")
	if err != nil || reloaded.Language != "typescript" || len(reloaded.RuntimeNeeds.Queues) != 1 {
		t.Fatalf("unexpected reloaded service: %+v err=%v", reloaded, err)
	}

	// ListServices returns both teamless nodes
	list, err := st.ListServices(ctx, store.ServiceFilter{})
	if err != nil || len(list) != 2 {
		t.Fatalf("expected 2 teamless services, got %d err=%v", len(list), err)
	}

	// Create and list a teamless repo
	repo := &domain.Repo{
		Name:   "zero-config/app",
		GitURL: "https://github.com/zero-config/app.git",
	}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatalf("create teamless repo: %v", err)
	}
	gotRepo, err := st.GetRepo(ctx, repo.ID)
	if err != nil || gotRepo.OwnerTeamID != "" || gotRepo.OwnerTeamName != "" {
		t.Fatalf("unexpected teamless repo: %+v err=%v", gotRepo, err)
	}
	repos, err := st.ListRepos(ctx)
	if err != nil || len(repos) != 1 {
		t.Fatalf("expected 1 teamless repo, got %d err=%v", len(repos), err)
	}

	// Confirm zero teams exist
	teams, err := st.ListTeams(ctx)
	if err != nil || len(teams) != 0 {
		t.Fatalf("expected 0 teams in DB, got %d", len(teams))
	}
}

func TestOutOfOrderObservations(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{"p", "c"} {
		if err := st.CreateService(ctx, &domain.Service{ID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Unix(1700000000, 0)
	end := start.Add(100 * time.Millisecond)
	for i, at := range []time.Time{end, start} {
		latency := float64(10 + i)
		if err := st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: "c", ProducerServiceID: "p", Source: domain.SourceOTLP, LastSeenAt: at, LatencyP99Ms: latency, CallCount: 1}); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: "p", Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /", LastSeenAt: at, LatencyP99Ms: latency, CallCount: 1}); err != nil {
			t.Fatal(err)
		}
	}
	deps, err := st.ListAllDependencies(ctx)
	if err != nil || len(deps) != 1 || !deps[0].FirstSeenAt.Equal(start) || !deps[0].LastSeenAt.Equal(end) || deps[0].LatencyP99Ms != 10 || deps[0].CallCount != 2 {
		t.Fatalf("unexpected dependencies %+v %v", deps, err)
	}
	ops, err := st.ListAllObservedOperations(ctx)
	if err != nil || len(ops) != 1 || !ops[0].FirstSeenAt.Equal(start) || !ops[0].LastSeenAt.Equal(end) || ops[0].LatencyP99Ms != 10 || ops[0].CallCount != 2 {
		t.Fatalf("unexpected observations %+v %v", ops, err)
	}
}
