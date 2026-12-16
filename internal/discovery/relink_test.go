package discovery_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/topology"
)

const relinkOrdersOpenAPI = `openapi: 3.0.3
info:
  title: Orders API
  version: "1.0.0"
servers:
  - url: https://api.orders.example/v1
paths:
  /orders/{id}:
    get:
      responses:
        "200":
          description: ok
  /orders:
    post:
      responses:
        "201":
          description: created
`

const relinkOrdersProto = `syntax = "proto3";
package orders.v1;

service OrderService {
  rpc GetOrder (GetOrderRequest) returns (GetOrderResponse);
  rpc CancelOrder (CancelOrderRequest) returns (CancelOrderResponse);
}

message GetOrderRequest { string id = 1; }
message GetOrderResponse { string id = 1; }
message CancelOrderRequest { string id = 1; }
message CancelOrderResponse { bool ok = 1; }
`

func TestRelinkMultiRepoHTTPOrderIndependentAndBlastRadiusProvenance(t *testing.T) {
	for _, tc := range []struct {
		name          string
		consumerFirst bool
	}{
		{name: "consumer first then producer", consumerFirst: true},
		{name: "producer first then consumer", consumerFirst: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, _, syncer, _ := setupDiscoveryTest(t)

			root := t.TempDir()
			repoA := filepath.Join(root, "orders")
			repoB := filepath.Join(root, "checkout")

			mustWriteFile(t, filepath.Join(repoA, "openapi.yaml"), relinkOrdersOpenAPI)
			mustWriteFile(t, filepath.Join(repoA, "server.ts"), "app.get('/v1/orders/:id', handler)\napp.post('/v1/orders', handler)\n")
			mustWriteFile(t, filepath.Join(repoB, "client.ts"), "const base = process.env.API_URL;\nfetch(base + '/v1/orders/' + id);\n")

			// Register both repos so RepoURL is populated for cross-repo provenance checks.
			ordersRepo := &domain.Repo{Name: "orders-repo", GitURL: repoA, DefaultBranch: "main"}
			checkoutRepo := &domain.Repo{Name: "checkout-repo", GitURL: repoB, DefaultBranch: "main"}
			if err := st.CreateRepo(ctx, ordersRepo); err != nil {
				t.Fatal(err)
			}
			if err := st.CreateRepo(ctx, checkoutRepo); err != nil {
				t.Fatal(err)
			}

			order := []*domain.Repo{ordersRepo, checkoutRepo}
			if tc.consumerFirst {
				order = []*domain.Repo{checkoutRepo, ordersRepo}
			}
			for _, repo := range order {
				if _, err := syncer.SyncRepo(ctx, repo.ID); err != nil {
					t.Fatalf("sync %s: %v", repo.Name, err)
				}
			}

			ordersSvc, err := st.GetServiceByName(ctx, "orders", "production")
			if err != nil {
				t.Fatal(err)
			}
			checkoutSvc, err := st.GetServiceByName(ctx, "checkout", "production")
			if err != nil {
				t.Fatal(err)
			}

			deps, err := st.ListDependencies(ctx, checkoutSvc.ID, ordersSvc.ID)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, d := range deps {
				if d.OperationKey == "GET /orders/{id}" && d.CallSite == "client.ts:2" && d.Source == domain.SourceStatic {
					found = true
					if d.InterfaceID == "" {
						t.Errorf("expected ProducerInterfaceID to be populated on relinked edge, got %+v", d)
					}
				}
			}
			if !found {
				t.Fatalf("expected relinked edge checkout -> orders GET /orders/{id} at client.ts:2, got %+v", deps)
			}

			// Verify BlastRadius provenance on orders returns checkout with RepoURL, CallSites, and Sources.
			gb := topology.NewGraphBuilder(st)
			br, err := gb.BlastRadius(ctx, ordersSvc.ID, "GET /orders/{id}", 2)
			if err != nil {
				t.Fatal(err)
			}
			if len(br.ImpactedServices) != 1 {
				t.Fatalf("expected 1 impacted service, got %+v", br.ImpactedServices)
			}
			hop := br.ImpactedServices[0]
			if hop.ServiceName != "checkout" {
				t.Fatalf("expected checkout hop, got %+v", hop)
			}
			if hop.RepoURL != repoB {
				t.Fatalf("expected hop RepoURL %q, got %q", repoB, hop.RepoURL)
			}
			if !slices.Equal(hop.CallSites, []string{"client.ts:2"}) {
				t.Fatalf("expected CallSites [client.ts:2], got %v", hop.CallSites)
			}
			if !slices.Equal(hop.Sources, []string{"static"}) {
				t.Fatalf("expected Sources [static], got %v", hop.Sources)
			}

			// Verify GraphEdge.CrossRepo and OperationEdgeStat.CallSite.
			graph, err := gb.BuildServiceGraph(ctx, "", "")
			if err != nil {
				t.Fatal(err)
			}
			edgeFound := false
			for _, e := range graph.Edges {
				if e.ConsumerName == "checkout" && e.ProducerName == "orders" {
					edgeFound = true
					if !e.CrossRepo {
						t.Fatalf("expected CrossRepo=true on checkout->orders edge, got %+v", e)
					}
					opFound := false
					for _, op := range e.Operations {
						if op.OperationKey == "GET /orders/{id}" && op.CallSite == "client.ts:2" {
							opFound = true
						}
					}
					if !opFound {
						t.Fatalf("expected CallSite client.ts:2 in edge operations, got %+v", e.Operations)
					}
				}
			}
			if !edgeFound {
				t.Fatalf("expected checkout->orders edge in graph, got %+v", graph.Edges)
			}
		})
	}
}

func TestRelinkPrunesRemovedCallWhilePreservingDeclaredAndOTLP(t *testing.T) {
	ctx := t.Context()
	st, _, syncer, _ := setupDiscoveryTest(t)

	root := t.TempDir()
	repoA := filepath.Join(root, "orders")
	repoB := filepath.Join(root, "checkout")

	mustWriteFile(t, filepath.Join(repoA, "openapi.yaml"), relinkOrdersOpenAPI)
	mustWriteFile(t, filepath.Join(repoB, "client.ts"), "fetch('https://api.orders.example/v1/orders/' + id);\n")

	if _, err := syncer.ScanAndImportDir(ctx, repoB, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := syncer.ScanAndImportDir(ctx, repoA, "", true); err != nil {
		t.Fatal(err)
	}

	ordersSvc, err := st.GetServiceByName(ctx, "orders", "production")
	if err != nil {
		t.Fatal(err)
	}
	checkoutSvc, err := st.GetServiceByName(ctx, "checkout", "production")
	if err != nil {
		t.Fatal(err)
	}

	// Add manual declared & OTLP edges between the same services.
	for _, src := range []domain.DependencySource{domain.SourceDeclared, domain.SourceOTLP} {
		dep := &domain.ServiceDependency{
			ConsumerServiceID: checkoutSvc.ID,
			ProducerServiceID: ordersSvc.ID,
			OperationKey:      "GET /orders/{id}",
			Source:            src,
			Status:            domain.DepActive,
			Confidence:        1.0,
		}
		if src == domain.SourceOTLP {
			dep.CallCount = 12
		}
		if err := st.UpsertDependency(ctx, dep); err != nil {
			t.Fatal(err)
		}
	}

	// Confirm static relinked edge exists before removal.
	deps, err := st.ListDependencies(ctx, checkoutSvc.ID, ordersSvc.ID)
	if err != nil {
		t.Fatal(err)
	}
	hasStatic := false
	for _, d := range deps {
		if d.Source == domain.SourceStatic && d.OperationKey == "GET /orders/{id}" {
			hasStatic = true
		}
	}
	if !hasStatic {
		t.Fatalf("expected static relinked edge before removal, got %+v", deps)
	}

	// Remove the call from Repo B and rescan Repo B.
	mustWriteFile(t, filepath.Join(repoB, "client.ts"), "export const noop = () => 1;\n")
	if _, err := syncer.ScanAndImportDir(ctx, repoB, "", true); err != nil {
		t.Fatal(err)
	}

	deps, err = st.ListDependencies(ctx, checkoutSvc.ID, ordersSvc.ID)
	if err != nil {
		t.Fatal(err)
	}
	var sources []domain.DependencySource
	for _, d := range deps {
		sources = append(sources, d.Source)
		if d.Source == domain.SourceStatic {
			t.Fatalf("expected stale static relink edge to be pruned, still found: %+v", d)
		}
	}
	if !slices.Contains(sources, domain.SourceDeclared) || !slices.Contains(sources, domain.SourceOTLP) {
		t.Fatalf("expected declared and otlp edges to stay intact, got %+v", deps)
	}
}

func TestRelinkCrossRepoGRPCWithoutLocalProto(t *testing.T) {
	for _, tc := range []struct {
		name     string
		file     string
		code     string
		wantSite string
	}{
		{
			name: "Go gRPC client",
			file: "client.go",
			code: `package checkout
import "example.org/gen/orderspb"
func lookup(conn any) {
	c := orderspb.NewOrderServiceClient(conn)
	c.GetOrder(ctx, req)
}
`,
			wantSite: "client.go:5",
		},
		{
			name:     "Python gRPC stub",
			file:     "client.py",
			code:     "stub = orders_pb2_grpc.OrderServiceStub(channel)\nstub.GetOrder(req)\n",
			wantSite: "client.py:2",
		},
		{
			name:     "TypeScript gRPC client",
			file:     "client.ts",
			code:     "const client = new OrderServiceClient(addr, creds);\nclient.getOrder(req, cb);\n",
			wantSite: "client.ts:2",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, _, syncer, _ := setupDiscoveryTest(t)

			root := t.TempDir()
			repoA := filepath.Join(root, "orders")
			repoB := filepath.Join(root, "checkout")

			mustWriteFile(t, filepath.Join(repoA, "proto", "orders.proto"), relinkOrdersProto)
			mustWriteFile(t, filepath.Join(repoB, tc.file), tc.code)

			// Consumer synced BEFORE producer, with zero .proto files in Repo B.
			if _, err := syncer.ScanAndImportDir(ctx, repoB, "", true); err != nil {
				t.Fatal(err)
			}
			if _, err := syncer.ScanAndImportDir(ctx, repoA, "", true); err != nil {
				t.Fatal(err)
			}

			ordersSvc, err := st.GetServiceByName(ctx, "orders", "production")
			if err != nil {
				t.Fatal(err)
			}
			checkoutSvc, err := st.GetServiceByName(ctx, "checkout", "production")
			if err != nil {
				t.Fatal(err)
			}

			deps, err := st.ListDependencies(ctx, checkoutSvc.ID, ordersSvc.ID)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, d := range deps {
				if d.OperationKey == "orders.v1.OrderService/GetOrder" && d.CallSite == tc.wantSite && d.Source == domain.SourceStatic {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected cross-repo gRPC edge orders.v1.OrderService/GetOrder at %s, got %+v", tc.wantSite, deps)
			}
		})
	}
}

func TestCrossRepoClientOpenAPISnapshotProtection(t *testing.T) {
	ctx := t.Context()
	st, _, syncer, _ := setupDiscoveryTest(t)

	root := t.TempDir()
	repoA := filepath.Join(root, "orders")
	repoB := filepath.Join(root, "checkout")

	mustWriteFile(t, filepath.Join(repoA, "openapi.yaml"), relinkOrdersOpenAPI)
	mustWriteFile(t, filepath.Join(repoA, "server.ts"), "app.get('/v1/orders/:id', handler)\napp.post('/v1/orders', handler)\n")

	// Repo B bundles an unimplemented copy of orders's OpenAPI spec alongside its client code.
	mustWriteFile(t, filepath.Join(repoB, "specs", "orders.yaml"), relinkOrdersOpenAPI)
	mustWriteFile(t, filepath.Join(repoB, "client.ts"), "fetch('https://api.orders.example/v1/orders/42')\n")

	if _, err := syncer.ScanAndImportDir(ctx, repoA, "", true); err != nil {
		t.Fatal(err)
	}
	scanB, err := syncer.ScanAndImportDir(ctx, repoB, "", true)
	if err != nil {
		t.Fatal(err)
	}

	ordersSvc, err := st.GetServiceByName(ctx, "orders", "production")
	if err != nil {
		t.Fatal(err)
	}
	checkoutSvc, err := st.GetServiceByName(ctx, "checkout", "production")
	if err != nil {
		t.Fatal(err)
	}

	// Repo B must NOT have published a duplicate producer contract.
	ifaces, err := st.ListInterfacesByService(ctx, checkoutSvc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ifaces) != 0 {
		t.Fatalf("expected checkout to have 0 published server interfaces, got %+v", ifaces)
	}
	if len(scanB.ClientSnapshots) != 1 || scanB.ClientSnapshots[0].Producer != "orders" {
		t.Fatalf("expected 1 client snapshot pointing to orders, got %+v", scanB.ClientSnapshots)
	}

	// Repo B must have a static consumer dependency toward orders.
	deps, err := st.ListDependencies(ctx, checkoutSvc.ID, ordersSvc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) == 0 {
		t.Fatalf("expected consumer dependency from checkout to orders, got none")
	}
}

func TestStubServiceUpgradePreservesRealProducerMetadata(t *testing.T) {
	ctx := t.Context()
	st, _, syncer, _ := setupDiscoveryTest(t)

	root := t.TempDir()
	repoA := filepath.Join(root, "orders")
	repoB := filepath.Join(root, "checkout")

	mustWriteFile(t, filepath.Join(repoB, "tessera.yaml"), `service: checkout
team: storefront
dependencies:
  - service: orders
`)
	mustWriteFile(t, filepath.Join(repoA, "tessera.yaml"), `service: orders
team: fulfillment
tier: critical
interfaces:
  - name: orders-http
    protocol: openapi
    spec: openapi.yaml
`)
	mustWriteFile(t, filepath.Join(repoA, "openapi.yaml"), relinkOrdersOpenAPI)
	mustWriteFile(t, filepath.Join(repoA, "main.go"), "package main\nfunc main() {}\n")

	checkoutRepo := &domain.Repo{Name: "checkout-repo", GitURL: repoB, DefaultBranch: "main"}
	ordersRepo := &domain.Repo{Name: "orders-repo", GitURL: repoA, DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, checkoutRepo); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRepo(ctx, ordersRepo); err != nil {
		t.Fatal(err)
	}

	// Sync consumer first: creates stub for "orders".
	if _, err := syncer.SyncRepo(ctx, checkoutRepo.ID); err != nil {
		t.Fatal(err)
	}
	stub, err := st.GetServiceByName(ctx, "orders", "production")
	if err != nil {
		t.Fatal(err)
	}
	if stub.RepoURL != "" || stub.OwnerTeamID != "" {
		t.Fatalf("expected stub service to have empty RepoURL and OwnerTeamID, got repo=%q team=%q", stub.RepoURL, stub.OwnerTeamID)
	}
	if stub.Metadata["tessera.stub"] != true {
		t.Fatalf("expected tessera.stub=true metadata on stub, got %+v", stub.Metadata)
	}

	// Sync producer second: upgrades stub in-place with real metadata.
	if _, err := syncer.SyncRepo(ctx, ordersRepo.ID); err != nil {
		t.Fatal(err)
	}
	upgraded, err := st.GetServiceByName(ctx, "orders", "production")
	if err != nil {
		t.Fatal(err)
	}
	if upgraded.ID != stub.ID {
		t.Fatalf("expected stub service ID %q to be preserved on upgrade, got %q", stub.ID, upgraded.ID)
	}
	if upgraded.RepoURL != repoA {
		t.Fatalf("expected upgraded RepoURL %q, got %q", repoA, upgraded.RepoURL)
	}
	if upgraded.OwnerTeamID == "" || upgraded.OwnerTeamName != "Fulfillment" {
		t.Fatalf("expected upgraded OwnerTeam Fulfillment, got id=%q name=%q", upgraded.OwnerTeamID, upgraded.OwnerTeamName)
	}
	if upgraded.Tier != domain.TierCritical {
		t.Fatalf("expected upgraded Tier critical, got %q", upgraded.Tier)
	}
	if _, stillStub := upgraded.Metadata["tessera.stub"]; stillStub {
		t.Fatalf("expected tessera.stub to be cleared after upgrade, got %+v", upgraded.Metadata)
	}
}

func TestOpenAPIBasePathDeclaredHostsEnvTargetsAndDepsFallback(t *testing.T) {
	t.Run("OpenAPI server basePath prefix and declared hosts", func(t *testing.T) {
		root := t.TempDir()
		write := func(rel, content string) { mustWriteFile(t, filepath.Join(root, "services", rel), content) }
		write("orders/tessera.yaml", `service: orders
hosts:
  - orders-gateway.internal
  - https://edge.orders.example/api/v2
interfaces:
  - name: orders-http
    protocol: openapi
    spec: openapi.yaml
`)
		write("orders/openapi.yaml", relinkOrdersOpenAPI)
		write("checkout/client.ts", `fetch("https://api.orders.example/v1/orders/42")
fetch("https://orders-gateway.internal/v1/orders", { method: "POST" })
fetch("https://edge.orders.example/api/v2/orders/99")
`)

		res, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var ops []string
		for _, d := range res.Dependencies {
			if d.Consumer == "checkout" && d.Producer == "orders" && d.OperationKey != "*" {
				ops = append(ops, d.OperationKey+"@"+d.Evidence)
			}
		}
		for _, want := range []string{
			"GET /orders/{id}@services/checkout/client.ts:1",
			"POST /orders@services/checkout/client.ts:2",
		} {
			if !slices.Contains(ops, want) {
				t.Fatalf("expected %q in deps, got %v", want, ops)
			}
		}
		// Verify endpoints were exposed on AutoDetectResult.
		hasOpenAPIEndpoint := false
		hasManifestHost := false
		for _, ep := range res.Endpoints {
			if ep.ServiceName == "orders" && ep.Host == "api.orders.example" && ep.BasePath == "/v1" && ep.Source == "openapi" {
				hasOpenAPIEndpoint = true
			}
			if ep.ServiceName == "orders" && ep.Host == "orders-gateway.internal" && ep.Source == "tessera.yaml" {
				hasManifestHost = true
			}
		}
		if !hasOpenAPIEndpoint || !hasManifestHost {
			t.Fatalf("missing expected endpoints: %+v", res.Endpoints)
		}
	})

	t.Run("env_targets and consumer deps env fallback", func(t *testing.T) {
		root := t.TempDir()
		write := func(rel, content string) { mustWriteFile(t, filepath.Join(root, "services", rel), content) }
		write("orders/openapi.yaml", relinkOrdersOpenAPI)
		write("billing/openapi.yaml", `openapi: 3.0.3
info: { title: Billing, version: "1.0.0" }
paths:
  /invoices/{id}:
    get:
      responses:
        "200": { description: ok }
`)
		// Consumer 1 uses explicit tessera.yaml env_targets.
		write("portal/tessera.yaml", `service: portal
env_targets:
  CUSTOM_TARGET_ORIGIN: orders
`)
		write("portal/client.ts", "fetch(process.env.CUSTOM_TARGET_ORIGIN + '/v1/orders/' + id)\n")

		// Consumer 2 declares dependency in tessera.yaml and uses an arbitrary env var name.
		write("worker/tessera.yaml", `service: worker
dependencies:
  - service: billing
`)
		write("worker/client.ts", "fetch(process.env.UPSTREAM_HOST_ADDR + '/invoices/' + id)\n")

		// Consumer 3 uses a generic base URL env var with no declared deps on a unique multi-segment path.
		write("web/client.ts", "fetch(process.env.NEXT_PUBLIC_API_URL + '/v1/orders/' + id)\n")

		res, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		edges := map[string]bool{}
		for _, d := range res.Dependencies {
			edges[d.Consumer+" -> "+d.Producer+" "+d.OperationKey] = true
		}
		for _, want := range []string{
			"portal -> orders GET /orders/{id}",
			"worker -> billing GET /invoices/{id}",
			"web -> orders GET /orders/{id}",
		} {
			if !edges[want] {
				t.Fatalf("missing expected edge %q; got %+v", want, res.Dependencies)
			}
		}
	})

	t.Run("DeleteService cleans up endpoints and outbound calls", func(t *testing.T) {
		ctx := t.Context()
		st, _, syncer, _ := setupDiscoveryTest(t)
		root := t.TempDir()
		repo := filepath.Join(root, "orders")
		mustWriteFile(t, filepath.Join(repo, "openapi.yaml"), relinkOrdersOpenAPI)
		mustWriteFile(t, filepath.Join(repo, "client.ts"), "fetch('https://downstream.example/v1/items')\n")
		if _, err := syncer.ScanAndImportDir(ctx, repo, "", true); err != nil {
			t.Fatal(err)
		}
		svc, err := st.GetServiceByName(ctx, "orders", "production")
		if err != nil {
			t.Fatal(err)
		}
		eps, err := st.ListServiceEndpoints(ctx)
		if err != nil || len(eps) == 0 {
			t.Fatalf("expected persisted endpoints before delete, got %+v, err=%v", eps, err)
		}
		calls, err := st.ListOutboundCalls(ctx)
		if err != nil || len(calls) == 0 {
			t.Fatalf("expected persisted outbound calls before delete, got %+v, err=%v", calls, err)
		}
		if err := st.DeleteService(ctx, svc.ID); err != nil {
			t.Fatal(err)
		}
		eps, err = st.ListServiceEndpoints(ctx)
		if err != nil || len(eps) != 0 {
			t.Fatalf("expected 0 endpoints after DeleteService, got %+v, err=%v", eps, err)
		}
		calls, err = st.ListOutboundCalls(ctx)
		if err != nil || len(calls) != 0 {
			t.Fatalf("expected 0 outbound calls after DeleteService, got %+v, err=%v", calls, err)
		}
	})
}

func TestWorkspaceMergesSharedInfraNodesWithoutCrashing(t *testing.T) {
	root := t.TempDir()
	repoA := filepath.Join(root, "orders")
	repoB := filepath.Join(root, "billing")
	if err := os.MkdirAll(repoA, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repoB, 0o750); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(repoA, "docker-compose.yml"), `services:
  orders:
    build: .
    depends_on: [postgres, kafka]
  postgres:
    image: postgres:16
  kafka:
    image: bitnami/kafka:3.7
`)
	mustWriteFile(t, filepath.Join(repoA, "server.ts"), "app.get('/orders', handler)\n")

	mustWriteFile(t, filepath.Join(repoB, "docker-compose.yml"), `services:
  billing:
    build: .
    depends_on: [postgres, kafka]
  postgres:
    image: postgres:16
  kafka:
    image: bitnami/kafka:3.7
`)
	mustWriteFile(t, filepath.Join(repoB, "server.ts"), "app.get('/invoices', handler)\n")

	res, err := discovery.AutoDetectWorkspace([]string{repoA, repoB}, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatalf("workspace scan crashed on shared infra nodes: %v", err)
	}
	byName := map[string]domain.DiscoveredService{}
	for _, s := range res.Services {
		byName[s.Name] = s
	}
	for _, want := range []struct {
		name string
		kind domain.NodeKind
	}{
		{"orders", domain.NodeService},
		{"billing", domain.NodeService},
		{"postgres", domain.NodeDatabase},
		{"kafka", domain.NodeQueue},
	} {
		got, ok := byName[want.name]
		if !ok || got.Kind != want.kind {
			t.Fatalf("expected %s (%s), got %+v", want.name, want.kind, byName)
		}
	}
	deps := map[string]bool{}
	for _, d := range res.Dependencies {
		deps[d.Consumer+" -> "+d.Producer] = true
	}
	for _, want := range []string{"orders -> postgres", "orders -> kafka", "billing -> postgres", "billing -> kafka"} {
		if !deps[want] {
			t.Fatalf("missing shared infra edge %q in %+v", want, res.Dependencies)
		}
	}
}

func TestRelinkPrunesRedundantWildcardEdges(t *testing.T) {
	ctx := t.Context()
	st, _, syncer, _ := setupDiscoveryTest(t)

	root := t.TempDir()
	repoA := filepath.Join(root, "orders")
	repoB := filepath.Join(root, "checkout")
	repoC := filepath.Join(root, "notifier")

	mustWriteFile(t, filepath.Join(repoA, "openapi.yaml"), relinkOrdersOpenAPI)
	mustWriteFile(t, filepath.Join(repoA, "server.ts"), "app.get('/v1/orders/:id', handler)\napp.post('/v1/orders', handler)\n")

	// Consumer B calls an exact operation via host and env.
	mustWriteFile(t, filepath.Join(repoB, "client.ts"), "const base = process.env.ORDERS_URL;\nfetch(base + '/v1/orders/' + id);\nfetch('https://api.orders.example/v1/orders', { method: 'POST' });\n")

	// Consumer C only references ORDERS_URL without an exact HTTP route.
	mustWriteFile(t, filepath.Join(repoC, "client.ts"), "export const endpoint = process.env.ORDERS_URL;\n")

	if _, err := syncer.ScanAndImportDir(ctx, repoB, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := syncer.ScanAndImportDir(ctx, repoC, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := syncer.ScanAndImportDir(ctx, repoA, "", true); err != nil {
		t.Fatal(err)
	}

	ordersSvc, err := st.GetServiceByName(ctx, "orders", "production")
	if err != nil {
		t.Fatal(err)
	}
	checkoutSvc, err := st.GetServiceByName(ctx, "checkout", "production")
	if err != nil {
		t.Fatal(err)
	}
	notifierSvc, err := st.GetServiceByName(ctx, "notifier", "production")
	if err != nil {
		t.Fatal(err)
	}

	// Checkout has exact edges to orders -> must NOT also have a redundant static "*".
	bDeps, err := st.ListDependencies(ctx, checkoutSvc.ID, ordersSvc.ID)
	if err != nil {
		t.Fatal(err)
	}
	var bOps []string
	for _, d := range bDeps {
		if d.Source == domain.SourceStatic {
			bOps = append(bOps, d.OperationKey)
		}
	}
	slices.Sort(bOps)
	wantBOps := []string{"GET /orders/{id}", "POST /orders"}
	if !slices.Equal(bOps, wantBOps) {
		t.Fatalf("checkout -> orders static ops = %v, want %v (no redundant '*')", bOps, wantBOps)
	}

	// Inject a stale static "*" edge between checkout and orders; RelinkStore must prune it.
	if err := st.UpsertDependency(ctx, &domain.ServiceDependency{
		ConsumerServiceID: checkoutSvc.ID,
		ProducerServiceID: ordersSvc.ID,
		OperationKey:      "*",
		Source:            domain.SourceStatic,
		Status:            domain.DepActive,
		Confidence:        0.8,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := discovery.RelinkStore(ctx, st); err != nil {
		t.Fatal(err)
	}
	bDeps, err = st.ListDependencies(ctx, checkoutSvc.ID, ordersSvc.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range bDeps {
		if d.Source == domain.SourceStatic && d.OperationKey == "*" {
			t.Fatalf("expected RelinkStore to prune existing static '*' edge, still found %+v", d)
		}
	}

	// Notifier has NO exact operation edges -> must retain its "*" edge.
	cDeps, err := st.ListDependencies(ctx, notifierSvc.ID, ordersSvc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cDeps) != 1 || cDeps[0].OperationKey != "*" || cDeps[0].Source != domain.SourceStatic {
		t.Fatalf("expected notifier -> orders to keep single '*' edge, got %+v", cDeps)
	}
}

func TestOrderIndependentClientOpenAPISnapshotProtection(t *testing.T) {
	t.Run("client-path heuristic skips publishing before producer imports", func(t *testing.T) {
		ctx := t.Context()
		st, _, syncer, _ := setupDiscoveryTest(t)

		root := t.TempDir()
		repoA := filepath.Join(root, "orders")
		repoB := filepath.Join(root, "checkout")

		mustWriteFile(t, filepath.Join(repoA, "openapi.yaml"), relinkOrdersOpenAPI)
		mustWriteFile(t, filepath.Join(repoA, "server.ts"), "app.get('/v1/orders/:id', handler)\napp.post('/v1/orders', handler)\n")

		// Consumer Repo B bundles a copy under clients/orders/openapi.yaml and is imported FIRST.
		mustWriteFile(t, filepath.Join(repoB, "clients", "orders", "openapi.yaml"), relinkOrdersOpenAPI)
		mustWriteFile(t, filepath.Join(repoB, "client.ts"), "fetch('https://api.orders.example/v1/orders/42')\n")

		scanB, err := syncer.ScanAndImportDir(ctx, repoB, "", true)
		if err != nil {
			t.Fatal(err)
		}
		if len(scanB.ClientSnapshots) != 1 || scanB.ClientSnapshots[0].RelPath != "clients/orders/openapi.yaml" {
			t.Fatalf("expected client snapshot detection on consumer-first scan, got %+v", scanB.ClientSnapshots)
		}

		checkoutSvc, err := st.GetServiceByName(ctx, "checkout", "production")
		if err != nil {
			t.Fatal(err)
		}
		ifacesB, err := st.ListInterfacesByService(ctx, checkoutSvc.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(ifacesB) != 0 {
			t.Fatalf("expected checkout to publish 0 producer interfaces, got %+v", ifacesB)
		}

		// Now import Producer Repo A.
		if _, err := syncer.ScanAndImportDir(ctx, repoA, "", true); err != nil {
			t.Fatal(err)
		}
		ordersSvc, err := st.GetServiceByName(ctx, "orders", "production")
		if err != nil {
			t.Fatal(err)
		}
		deps, err := st.ListDependencies(ctx, checkoutSvc.ID, ordersSvc.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(deps) != 1 || deps[0].OperationKey != "GET /orders/{id}" {
			t.Fatalf("expected single relinked GET /orders/{id} edge, got %+v", deps)
		}
	})

	t.Run("RelinkStore retracts misattributed snapshot after consumer-first import", func(t *testing.T) {
		ctx := t.Context()
		st, _, syncer, _ := setupDiscoveryTest(t)

		root := t.TempDir()
		repoA := filepath.Join(root, "orders")
		repoB := filepath.Join(root, "checkout")

		mustWriteFile(t, filepath.Join(repoA, "openapi.yaml"), relinkOrdersOpenAPI)
		mustWriteFile(t, filepath.Join(repoA, "server.ts"), "app.get('/v1/orders/:id', handler)\napp.post('/v1/orders', handler)\n")

		// Consumer Repo B puts the copy in a neutral specs/ directory and imports BEFORE Repo A.
		mustWriteFile(t, filepath.Join(repoB, "specs", "orders.yaml"), relinkOrdersOpenAPI)
		mustWriteFile(t, filepath.Join(repoB, "client.ts"), "fetch('https://api.orders.example/v1/orders/42')\n")

		if _, err := syncer.ScanAndImportDir(ctx, repoB, "", true); err != nil {
			t.Fatal(err)
		}
		checkoutSvc, err := st.GetServiceByName(ctx, "checkout", "production")
		if err != nil {
			t.Fatal(err)
		}
		// Before Repo A imports, Repo B published its spec.
		beforeSummaries, err := st.ActiveContractSummaries(ctx, []string{checkoutSvc.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(beforeSummaries[checkoutSvc.ID]) != 1 {
			t.Fatalf("expected 1 active contract on checkout before producer import, got %+v", beforeSummaries)
		}

		// Now import Producer Repo A (which has real server-route implementations).
		if _, err := syncer.ScanAndImportDir(ctx, repoA, "", true); err != nil {
			t.Fatal(err)
		}
		ordersSvc, err := st.GetServiceByName(ctx, "orders", "production")
		if err != nil {
			t.Fatal(err)
		}

		// RelinkStore must have retracted checkout's misattributed interface!
		afterSummaries, err := st.ActiveContractSummaries(ctx, []string{checkoutSvc.ID, ordersSvc.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(afterSummaries[checkoutSvc.ID]) != 0 {
			t.Fatalf("expected checkout's misattributed snapshot interface to be retracted, got %+v", afterSummaries[checkoutSvc.ID])
		}
		if len(afterSummaries[ordersSvc.ID]) != 1 {
			t.Fatalf("expected orders to own 1 active contract, got %+v", afterSummaries[ordersSvc.ID])
		}

		// And checkout -> orders must now be linked on GET /orders/{id} without a redundant '*'.
		deps, err := st.ListDependencies(ctx, checkoutSvc.ID, ordersSvc.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(deps) != 1 || deps[0].OperationKey != "GET /orders/{id}" {
			t.Fatalf("expected single relinked GET /orders/{id} edge after retraction, got %+v", deps)
		}
	})
}
