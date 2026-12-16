package discovery_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func setupDiscoveryTest(t *testing.T) (*sqlstore.SQLStore, *coordinator.Coordinator, *discovery.GitSyncer, *domain.Team) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := engine.NewRegistry(openapi.New(), grpcengine.New(), graphqlengine.New())
	coord := coordinator.New(st, reg, nil, false)
	syncer := discovery.NewGitSyncer(st, coord, filepath.Join(t.TempDir(), "cache"), nil)

	team := &domain.Team{Name: "Platform", Slug: "platform"}
	if err := st.CreateTeam(ctx, team); err != nil {
		t.Fatalf("create team: %v", err)
	}
	return st, coord, syncer, team
}

func buildSampleRepoDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()

	// CODEOWNERS
	mustWriteFile(t, filepath.Join(root, "CODEOWNERS"), `
/services/orders-api/ @acme/commerce
/services/billing-svc/ @acme/payments
/apps/web-bff/ @acme/web
`)

	// docker-compose.yml with depends_on + env URLs + infra postgres service
	mustWriteFile(t, filepath.Join(root, "docker-compose.yml"), `
services:
  postgres:
    image: postgres:16-alpine
  orders-api:
    build: ./services/orders-api
    depends_on:
      - postgres
  billing-svc:
    build:
      context: ./services/billing-svc
    environment:
      ORDERS_API_URL: http://orders-api:8080
  checkout-svc:
    build: ./services/checkout-svc
    depends_on:
      orders-api:
        condition: service_healthy
    environment:
      - BILLING_GRPC_ADDR=billing-svc:9090
  web-bff:
    build: ./apps/web-bff
    environment:
      CHECKOUT_ENDPOINT: https://checkout-svc/api
`)

	// Kubernetes manifest with Deployment + env dependency
	mustWriteFile(t, filepath.Join(root, "k8s", "fulfillment.yaml"), `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: fulfillment-worker
spec:
  template:
    spec:
      containers:
        - name: worker
          image: acme/fulfillment:latest
          env:
            - name: ORDERS_URL
              value: http://orders-api.prod.svc.cluster.local:8080
---
apiVersion: v1
kind: Service
metadata:
  name: fulfillment-worker
spec:
  ports:
    - port: 8080
`)

	// OpenAPI spec for orders-api
	mustWriteFile(t, filepath.Join(root, "services", "orders-api", "openapi.yaml"), `
openapi: 3.0.3
info:
  title: Orders API
  version: "1.0.0"
paths:
  /orders/{id}:
    get:
      summary: Get order
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                required: [id, currency]
                properties:
                  id: { type: string }
                  currency: { type: string }
`)

	// gRPC proto spec for billing-svc
	mustWriteFile(t, filepath.Join(root, "services", "billing-svc", "billing.proto"), `
syntax = "proto3";
package billing.v1;

message ChargeRequest {
  string order_id = 1;
  int64 amount_cents = 2;
}

message ChargeResponse {
  string charge_id = 1;
}

service BillingService {
  rpc CreateCharge(ChargeRequest) returns (ChargeResponse);
}
`)

	// GraphQL schema for web-bff
	mustWriteFile(t, filepath.Join(root, "apps", "web-bff", "schema.graphql"), `
type Query {
  order(id: ID!): OrderSummary
}

type OrderSummary {
  id: ID!
  status: String!
}
`)

	// Directory stub for checkout-svc
	if err := os.MkdirAll(filepath.Join(root, "services", "checkout-svc"), 0o755); err != nil {
		t.Fatal(err)
	}

	return root
}

func TestAutoDetectAndScanImportFullStack(t *testing.T) {
	ctx := context.Background()
	st, _, syncer, team := setupDiscoveryTest(t)
	repoDir := buildSampleRepoDir(t)

	// 1. Dry-run scan (autoImport=false)
	dryResp, err := syncer.ScanAndImportDir(ctx, repoDir, team.ID, false)
	if err != nil {
		t.Fatalf("dry scan failed: %v", err)
	}
	if dryResp.Imported {
		t.Fatalf("expected Imported=false on dry run")
	}
	if len(dryResp.Specs) != 3 {
		t.Fatalf("expected 3 specs (openapi, grpc, graphql), got %d: %+v", len(dryResp.Specs), dryResp.Specs)
	}
	// Verify postgres was discovered as a NodeDatabase alongside all 5 app services
	svcKinds := map[string]domain.NodeKind{}
	for _, s := range dryResp.Services {
		svcKinds[s.Name] = s.Kind
	}
	for _, want := range []string{"orders-api", "billing-svc", "checkout-svc", "web-bff", "fulfillment-worker"} {
		if svcKinds[want] != domain.NodeService {
			t.Fatalf("expected service %q (kind=service) to be auto-detected; got %+v", want, dryResp.Services)
		}
	}
	if svcKinds["postgres"] != domain.NodeDatabase {
		t.Fatalf("expected compose postgres to be discovered as kind=database, got %q", svcKinds["postgres"])
	}

	// Verify inferred static dependencies
	depPairs := map[string]string{}
	for _, d := range dryResp.Dependencies {
		depPairs[d.Consumer+"->"+d.Producer] = d.Source
	}
	wantDeps := []string{
		"billing-svc->orders-api",
		"checkout-svc->orders-api",
		"checkout-svc->billing-svc",
		"web-bff->checkout-svc",
		"fulfillment-worker->orders-api",
	}
	for _, pair := range wantDeps {
		if _, ok := depPairs[pair]; !ok {
			t.Fatalf("expected inferred dependency %s, got %+v", pair, depPairs)
		}
	}

	// 2. Full import (autoImport=true)
	impResp, err := syncer.ScanAndImportDir(ctx, repoDir, team.ID, true)
	if err != nil {
		t.Fatalf("import scan failed: %v", err)
	}
	if !impResp.Imported || impResp.Report == nil {
		t.Fatalf("expected Imported=true and Report populated")
	}
	if impResp.Report.ContractsPublished != 3 {
		t.Fatalf("expected 3 contracts published, got %+v", impResp.Report)
	}
	if impResp.Report.DependenciesInferred < 5 {
		t.Fatalf("expected >=5 dependencies inferred, got %+v", impResp.Report)
	}
	if len(impResp.Report.Errors) > 0 {
		t.Fatalf("unexpected import errors: %+v", impResp.Report.Errors)
	}

	// Verify services, database node, contracts, CODEOWNERS teams, and static edges persisted in SQLite
	svcs, err := st.ListServices(ctx, store.ServiceFilter{Limit: 100})
	if err != nil || len(svcs) != 6 {
		t.Fatalf("expected 6 nodes (5 services + postgres database) in store, got %d (err=%v)", len(svcs), err)
	}
	ordersSvc, err := st.GetServiceByName(ctx, "orders-api", "production")
	if err != nil {
		t.Fatalf("orders-api not found: %v", err)
	}
	if ordersSvc.OwnerTeamName != "Commerce" {
		t.Fatalf("expected CODEOWNERS team Commerce for orders-api, got %q", ordersSvc.OwnerTeamName)
	}
	ifaces, _ := st.ListInterfacesByService(ctx, ordersSvc.ID)
	if len(ifaces) != 1 || ifaces[0].Protocol != domain.ProtocolOpenAPI || ifaces[0].ActiveContractID == "" {
		t.Fatalf("unexpected orders interfaces: %+v", ifaces)
	}

	deps, _ := st.ListAllDependencies(ctx)
	if len(deps) < 5 {
		t.Fatalf("expected >=5 persisted dependencies, got %d", len(deps))
	}
}

func TestSyncRepoCreatesBreakingChangeSetAndAudit(t *testing.T) {
	ctx := context.Background()
	st, _, syncer, team := setupDiscoveryTest(t)
	repoDir := buildSampleRepoDir(t)

	repo := &domain.Repo{
		Name:                "acme/monorepo",
		GitURL:              repoDir,
		DefaultBranch:       "main",
		OwnerTeamID:         team.ID,
		SyncEnabled:         true,
		PollIntervalSeconds: 60,
	}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatalf("create repo: %v", err)
	}

	// Initial sync publishes all 3 contracts and infers static dependencies
	rep1, err := syncer.SyncRepo(ctx, repo.ID)
	if err != nil {
		t.Fatalf("first sync failed: %v", err)
	}
	if rep1.ContractsPublished != 3 || rep1.ChangeSetsCreated != 0 {
		t.Fatalf("unexpected first sync report: %+v", rep1)
	}

	// Mutate orders-api OpenAPI spec with a BREAKING change (remove required response property `currency`)
	mustWriteFile(t, filepath.Join(repoDir, "services", "orders-api", "openapi.yaml"), `
openapi: 3.0.3
info:
  title: Orders API
  version: "2.0.0"
paths:
  /orders/{id}:
    get:
      summary: Get order
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                required: [id]
                properties:
                  id: { type: string }
`)

	// Second sync should detect breaking change affecting checkout-svc, billing-svc, fulfillment-worker and open an atomic ChangeSet!
	rep2, err := syncer.SyncRepo(ctx, repo.ID)
	if err != nil {
		t.Fatalf("second sync failed: %v", err)
	}
	if rep2.ChangeSetsCreated != 1 {
		t.Fatalf("expected 1 ChangeSet created on breaking spec sync, got %+v", rep2)
	}

	// Verify Repo persisted LastSyncedAt & LastSyncSummary
	updatedRepo, err := st.GetRepo(ctx, repo.ID)
	if err != nil {
		t.Fatalf("get repo: %v", err)
	}
	if updatedRepo.LastSyncedAt == nil || updatedRepo.LastSyncSummary == nil || updatedRepo.LastSyncError != "" {
		t.Fatalf("unexpected updated repo sync state: %+v", updatedRepo)
	}

	// Verify audit event logged
	events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityType: "repo", EntityID: repo.ID, Action: "repo.synced"})
	if err != nil || len(events) != 2 {
		t.Fatalf("expected 2 repo.synced audit events, got %d (err=%v)", len(events), err)
	}

	// Verify RepoPoller skips recently synced repos and syncs overdue ones
	past := time.Now().UTC().Add(-2 * time.Hour)
	updatedRepo.LastSyncedAt = &past
	if err := st.UpdateRepo(ctx, updatedRepo); err != nil {
		t.Fatalf("backdate repo: %v", err)
	}
	poller := discovery.NewRepoPoller(st, syncer, time.Minute, nil)
	poller.PollOnce(ctx)

	afterPoll, err := st.GetRepo(ctx, repo.ID)
	if err != nil || afterPoll.LastSyncedAt == nil || !afterPoll.LastSyncedAt.After(past) {
		t.Fatalf("expected RepoPoller to sync overdue repo: %v", err)
	}
	if afterPoll.LastSyncError != "" || afterPoll.LastSyncSummary == nil || afterPoll.LastSyncSummary.ChangeSetsCreated != 0 {
		t.Fatalf("retry should reuse the pending review: %+v", afterPoll)
	}
	pending, err := st.ListChangeSets(ctx, store.ChangeSetFilter{Status: domain.ChangeSetPending})
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected one proposal after repeated poll: %+v %v", pending, err)
	}
}

func TestSyncRepoWithFileGitRemote(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	ctx := context.Background()
	st, _, syncer, team := setupDiscoveryTest(t)

	// Initialize a real git repository in temp dir
	srcDir := buildSampleRepoDir(t)
	runCmd(t, srcDir, "git", "init", "-b", "main")
	runCmd(t, srcDir, "git", "config", "user.email", "test@tessera.dev")
	runCmd(t, srcDir, "git", "config", "user.name", "Tessera Test")
	runCmd(t, srcDir, "git", "add", ".")
	runCmd(t, srcDir, "git", "commit", "-m", "initial specs")

	repo := &domain.Repo{
		Name:                "local-git/sample",
		GitURL:              "file://" + srcDir,
		DefaultBranch:       "main",
		OwnerTeamID:         team.ID,
		SyncEnabled:         true,
		PollIntervalSeconds: 300,
	}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatalf("create repo: %v", err)
	}

	rep, err := syncer.SyncRepo(ctx, repo.ID)
	if err != nil {
		t.Fatalf("git file:// sync failed: %v", err)
	}
	if rep.CommitSHA == "" || rep.ContractsPublished != 3 {
		t.Fatalf("unexpected git sync report: %+v", rep)
	}

	// Second sync exercises fetch + reset --hard path
	rep2, err := syncer.SyncRepo(ctx, repo.ID)
	if err != nil {
		t.Fatalf("second git sync failed: %v", err)
	}
	if rep2.CommitSHA != rep.CommitSHA {
		t.Fatalf("expected same commit SHA %s, got %s", rep.CommitSHA, rep2.CommitSHA)
	}
}

func TestValidateGitSourceSecurity(t *testing.T) {
	bad := []string{
		"",
		"--upload-pack=evil",
		"-oProxyCommand=evil",
		"/tmp/../etc/passwd",
		"file:///tmp/../etc",
		"https://github.com/acme/repo\nmalicious",
	}
	for _, in := range bad {
		if _, _, err := discovery.ValidateGitSource(in); err == nil {
			t.Fatalf("expected ValidateGitSource(%q) to fail", in)
		}
	}
	if isLocal, _, err := discovery.ValidateGitSource("https://github.com/acme/orders.git"); err != nil || isLocal {
		t.Fatalf("expected valid remote https URL, got isLocal=%v err=%v", isLocal, err)
	}
	if isLocal, _, err := discovery.ValidateGitSource("git@github.com:acme/orders.git"); err != nil || isLocal {
		t.Fatalf("expected valid git@ URL, got isLocal=%v err=%v", isLocal, err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runCmd(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v failed: %v\n%s", name, args, err, string(out))
	}
}

func TestSyncHonorsManifestSpecPathsAndGuarantees(t *testing.T) {
	ctx := t.Context()
	st, _, syncer, _ := setupDiscoveryTest(t)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "tessera.yaml"), `service: orders
interfaces:
  - name: public
    spec: public/api.yaml
    guarantees:
      latency_p99_ms: 110
      max_error_rate_pct: 0.1
  - name: private
    spec: private/api.yaml
`)
	mustWriteFile(t, filepath.Join(root, "public", "api.yaml"), "openapi: 3.0.3\npaths: {}\n")
	mustWriteFile(t, filepath.Join(root, "private", "api.yaml"), "openapi: 3.0.3\npaths: {}\n")
	mustWriteFile(t, filepath.Join(root, "services", "worker", "index.js"), `app.get("/health", health)`)
	repo := &domain.Repo{Name: "acme/orders", GitURL: root, SpecPaths: []string{"public/"}}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	rep, err := syncer.SyncRepo(ctx, repo.ID)
	if err != nil || rep.ContractsPublished != 1 || rep.SpecsFound != 1 {
		t.Fatalf("sync: %+v, %v", rep, err)
	}
	svc, err := st.GetServiceByName(ctx, "orders", "production")
	if err != nil {
		t.Fatal(err)
	}
	iface, err := st.GetInterfaceByName(ctx, svc.ID, "public")
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.GetActiveContract(ctx, iface.ID)
	if err != nil {
		t.Fatal(err)
	}
	g := c.Guarantees
	if g == nil || g.LatencyP99Ms == nil || *g.LatencyP99Ms != 110 || g.MaxErrorRatePct == nil || *g.MaxErrorRatePct != 0.1 {
		t.Fatalf("lost manifest guarantees: %+v", g)
	}
}

func TestScanDifferentRemotesWithSameBasename(t *testing.T) {
	_, _, syncer, _ := setupDiscoveryTest(t)
	for _, name := range []string{"orders", "billing"} {
		dir := filepath.Join(t.TempDir(), "service")
		mustWriteFile(t, filepath.Join(dir, "tessera.yaml"), "service: "+name+"\n")
		runCmd(t, dir, "git", "init", "-b", "main")
		runCmd(t, dir, "git", "add", "tessera.yaml")
		runCmd(t, dir, "git", "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "init")
		res, err := syncer.ScanAndImport(t.Context(), "file://"+dir, "", false, false)
		if err != nil || len(res.Services) != 1 || res.Services[0].Name != name {
			t.Fatalf("expected %s from %s, got %+v %v", name, dir, res, err)
		}
	}
}

func TestRescanRestoresAllFieldCoverage(t *testing.T) {
	ctx := t.Context()
	st, _, syncer, _ := setupDiscoveryTest(t)
	root := t.TempDir()
	const manifest = `service: billing
dependencies:
  - service: orders
    operations: ["GET /orders"]
`
	for i, extra := range []string{"    used_fields: [id]\n", "", "    used_fields: [id]\n  - service: orders\n    operations: [\"GET /orders\"]\n"} {
		mustWriteFile(t, filepath.Join(root, "tessera.yaml"), manifest+extra)
		if _, err := syncer.ScanAndImport(ctx, root, "", true, false); err != nil {
			t.Fatal(err)
		}
		deps, err := st.ListDependencies(ctx, "", "")
		if err != nil || len(deps) != 1 {
			t.Fatalf("scan %d: %+v %v", i, deps, err)
		}
		if i == 0 && len(deps[0].UsedFields) != 1 || i > 0 && len(deps[0].UsedFields) != 0 {
			t.Fatalf("scan %d: wrong field scope %+v", i, deps[0])
		}
	}
}

func TestLocalScanPopulatesRepoURLAndStripsCredentials(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	ctx := t.Context()
	st, _, syncer, _ := setupDiscoveryTest(t)

	root := t.TempDir()
	ordersDir := filepath.Join(root, "orders")
	checkoutDir := filepath.Join(root, "checkout")

	mustWriteFile(t, filepath.Join(ordersDir, "openapi.yaml"), `openapi: 3.0.3
info: { title: Orders API, version: "1.0.0" }
servers: [{ url: https://api.orders.example/v1 }]
paths:
  /orders/{id}:
    get:
      responses: { "200": { description: ok } }
`)
	runCmd(t, ordersDir, "git", "init", "-b", "main")
	runCmd(t, ordersDir, "git", "remote", "add", "origin", "https://bot:secret-token@github.com/acme/orders.git")
	runCmd(t, ordersDir, "git", "add", ".")
	runCmd(t, ordersDir, "git", "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "init")

	// Second local repo without a git remote falls back to local://<basename>.
	mustWriteFile(t, filepath.Join(checkoutDir, "client.ts"), "fetch('https://api.orders.example/v1/orders/' + id)\n")

	if _, err := syncer.ScanAndImportDir(ctx, ordersDir, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := syncer.ScanAndImportDir(ctx, checkoutDir, "", true); err != nil {
		t.Fatal(err)
	}

	ordersSvc, err := st.GetServiceByName(ctx, "orders", "production")
	if err != nil {
		t.Fatal(err)
	}
	if ordersSvc.RepoURL != "https://github.com/acme/orders.git" {
		t.Fatalf("orders RepoURL = %q, want credential-free origin URL", ordersSvc.RepoURL)
	}
	checkoutSvc, err := st.GetServiceByName(ctx, "checkout", "production")
	if err != nil {
		t.Fatal(err)
	}
	if checkoutSvc.RepoURL != "local://checkout" {
		t.Fatalf("checkout RepoURL = %q, want local://checkout", checkoutSvc.RepoURL)
	}
}
