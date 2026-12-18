package cli

import (
	"context"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// SeedDemo populates a rich, realistic microservice topology (HTTP OpenAPI + gRPC + GraphQL,
// sample traffic, a pending atomic ChangeSet, and shadow and SLO drift findings)
// when the database is empty.
func SeedDemo(ctx context.Context, st store.Store, coord *coordinator.Coordinator) error {
	teams, err := st.ListTeams(ctx)
	if err != nil || len(teams) > 0 {
		return err
	}
	existingSvcs, err := st.ListServices(ctx, store.ServiceFilter{Limit: 1})
	if err != nil || len(existingSvcs) > 0 {
		return err
	}

	commerce := &domain.Team{Name: "Commerce Core", Slug: "commerce", SlackChannel: "#commerce-eng"}
	payments := &domain.Team{Name: "Payments", Slug: "payments", SlackChannel: "#payments-oncall"}
	web := &domain.Team{Name: "Web Experience", Slug: "web", SlackChannel: "#web-platform"}
	for _, t := range []*domain.Team{commerce, payments, web} {
		if err := st.CreateTeam(ctx, t); err != nil {
			return err
		}
	}

	orders := &domain.Service{
		Name:        "orders-api",
		DisplayName: "Orders API",
		Description: "Core order lifecycle HTTP & gRPC service",
		OwnerTeamID: commerce.ID,
		Kind:        domain.NodeService,
		Language:    "go",
		Tier:        domain.TierCritical,
		RepoURL:     "https://github.com/acme/orders-api",
		Tags:        []string{"core", "pci"},
		RuntimeNeeds: &domain.RuntimeNeeds{
			EnvVars:        []string{"DATABASE_URL", "KAFKA_BROKERS", "OTEL_EXPORTER_OTLP_ENDPOINT"},
			Databases:      []string{"postgres:orders-db"},
			Queues:         []string{"kafka:order-events"},
			InferredOwners: []string{"@acme/commerce", "Alice Chen", "Evan Volgas"},
			ExposedRoutes:  []string{"GET /orders/{id}", "POST /orders", "GET /orders/legacy-export"},
		},
	}
	billing := &domain.Service{
		Name:        "billing-svc",
		DisplayName: "Billing Service",
		Description: "Invoicing, ledger, and payment capture",
		OwnerTeamID: payments.ID,
		Kind:        domain.NodeService,
		Language:    "go",
		Tier:        domain.TierCritical,
		RepoURL:     "https://github.com/acme/billing-svc",
		Tags:        []string{"payments"},
		RuntimeNeeds: &domain.RuntimeNeeds{
			EnvVars:        []string{"DATABASE_URL", "STRIPE_API_KEY", "ORDERS_API_URL"},
			Databases:      []string{"postgres:orders-db"},
			ExternalAPIs:   []string{"stripe-api"},
			InferredOwners: []string{"@acme/payments", "Marcus Vance"},
			ExposedRoutes:  []string{"POST /charges"},
		},
	}
	checkout := &domain.Service{
		Name:        "checkout-svc",
		DisplayName: "Checkout Orchestrator",
		Description: "Cart-to-order checkout workflow",
		OwnerTeamID: commerce.ID,
		Kind:        domain.NodeService,
		Language:    "typescript",
		Tier:        domain.TierCritical,
		RepoURL:     "https://github.com/acme/checkout-svc",
		RuntimeNeeds: &domain.RuntimeNeeds{
			EnvVars:        []string{"REDIS_URL", "ORDERS_API_URL", "BILLING_SERVICE_URL"},
			Databases:      []string{"redis:session-cache"},
			InferredOwners: []string{"@acme/commerce", "Priya Patel"},
			ExposedRoutes:  []string{"POST /checkout"},
		},
	}
	webBFF := &domain.Service{
		Name:        "web-bff",
		DisplayName: "Web BFF",
		Description: "GraphQL backend-for-frontend powering storefront",
		OwnerTeamID: web.ID,
		Kind:        domain.NodeService,
		Language:    "typescript",
		Tier:        domain.TierStandard,
		RepoURL:     "https://github.com/acme/web-bff",
		RuntimeNeeds: &domain.RuntimeNeeds{
			EnvVars:        []string{"REDIS_URL", "CHECKOUT_ENDPOINT"},
			Databases:      []string{"redis:session-cache"},
			InferredOwners: []string{"@acme/web", "Samira Ali"},
			ExposedRoutes:  []string{"POST /graphql"},
		},
	}
	fulfillment := &domain.Service{
		Name:        "fulfillment-worker",
		DisplayName: "Fulfillment Worker",
		Description: "Warehouse pick/pack and shipping dispatch",
		OwnerTeamID: commerce.ID,
		Kind:        domain.NodeService,
		Language:    "python",
		Tier:        domain.TierStandard,
		RuntimeNeeds: &domain.RuntimeNeeds{
			EnvVars:        []string{"KAFKA_BROKERS", "ORDERS_GRPC_ADDR"},
			Queues:         []string{"kafka:order-events"},
			InferredOwners: []string{"@acme/commerce", "Devon Brooks"},
		},
	}

	// First-class infrastructure & external dependency nodes (no fake team required!)
	ordersDB := &domain.Service{
		Name:        "postgres:orders-db",
		DisplayName: "Orders PostgreSQL",
		Description: "Primary transactional PostgreSQL 16 database",
		Kind:        domain.NodeDatabase,
		Tier:        domain.TierCritical,
		Tags:        []string{"database", "postgres"},
	}
	sessionCache := &domain.Service{
		Name:        "redis:session-cache",
		DisplayName: "Session Redis Cache",
		Description: "Low-latency cart & session Redis cluster",
		Kind:        domain.NodeDatabase,
		Tier:        domain.TierStandard,
		Tags:        []string{"database", "redis", "cache"},
	}
	orderEvents := &domain.Service{
		Name:        "kafka:order-events",
		DisplayName: "Order Events Kafka",
		Description: "Async order lifecycle event stream topic",
		Kind:        domain.NodeQueue,
		Tier:        domain.TierCritical,
		Tags:        []string{"queue", "kafka"},
	}
	stripeAPI := &domain.Service{
		Name:        "stripe-api",
		DisplayName: "Stripe API",
		Description: "External payment gateway (api.stripe.com)",
		Kind:        domain.NodeExternal,
		Tier:        domain.TierCritical,
		Tags:        []string{"external", "payments"},
	}

	for _, s := range []*domain.Service{orders, billing, checkout, webBFF, fulfillment, ordersDB, sessionCache, orderEvents, stripeAPI} {
		if err := st.CreateService(ctx, s); err != nil {
			return err
		}
	}

	p99Orders := 120.0
	avail := 99.95
	idem := true

	ordersOpenAPI := `openapi: 3.0.3
info:
  title: Orders HTTP API
  version: "1.0.0"
paths:
  /orders/{id}:
    get:
      summary: Fetch an order by ID
      parameters:
        - name: id
          in: path
          required: true
          schema: { type: string }
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                required: [id, customer_id, total_cents, currency, status]
                properties:
                  id: { type: string }
                  customer_id: { type: string }
                  total_cents: { type: integer }
                  currency: { type: string }
                  status: { type: string, enum: [pending, paid, shipped] }
  /orders:
    post:
      summary: Create a new order
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [customer_id, items]
              properties:
                customer_id: { type: string }
                items: { type: array, items: { type: string } }
      responses:
        "201":
          description: Created
          content:
            application/json:
              schema:
                type: object
                required: [id, status]
                properties:
                  id: { type: string }
                  status: { type: string }
  /orders/legacy-export:
    get:
      summary: Legacy CSV export (zero traffic)
      responses:
        "200":
          description: OK
`

	ordersProto := `syntax = "proto3";
package orders.v1;

message GetOrderRequest {
  string order_id = 1;
}

message Order {
  string order_id = 1;
  string customer_id = 2;
  int64 total_cents = 3;
  string currency = 4;
}

service OrderService {
  rpc GetOrder(GetOrderRequest) returns (Order);
}
`

	billingOpenAPI := `openapi: 3.0.3
info:
  title: Billing API
  version: "1.0.0"
paths:
  /charges:
    post:
      summary: Capture payment charge
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [order_id, amount_cents, currency]
              properties:
                order_id: { type: string }
                amount_cents: { type: integer }
                currency: { type: string }
      responses:
        "201":
          description: Charged
          content:
            application/json:
              schema:
                type: object
                required: [charge_id, status]
                properties:
                  charge_id: { type: string }
                  status: { type: string }
`

	webGraphQL := `type Query {
  order(id: ID!): OrderView
}
type OrderView {
  id: ID!
  status: String!
  totalCents: Int!
}
`

	if _, err := coord.Publish(ctx, coordinator.PublishInput{
		ServiceID: orders.ID,
		Actor:     "demo-seed",
		Interfaces: []coordinator.InterfaceSubmission{
			{
				InterfaceName: "orders-http",
				Protocol:      domain.ProtocolOpenAPI,
				RawSpec:       ordersOpenAPI,
				Guarantees:    &domain.ServiceGuarantees{LatencyP99Ms: &p99Orders, AvailabilityPct: &avail, AuthScheme: "bearer", Idempotent: &idem},
			},
			{
				InterfaceName: "orders-grpc",
				Protocol:      domain.ProtocolGRPC,
				RawSpec:       ordersProto,
			},
		},
	}); err != nil {
		return err
	}
	if _, err := coord.Publish(ctx, coordinator.PublishInput{
		ServiceID: billing.ID,
		Actor:     "demo-seed",
		Interfaces: []coordinator.InterfaceSubmission{{
			InterfaceName: "billing-http",
			Protocol:      domain.ProtocolOpenAPI,
			RawSpec:       billingOpenAPI,
		}},
	}); err != nil {
		return err
	}
	if _, err := coord.Publish(ctx, coordinator.PublishInput{
		ServiceID: webBFF.ID,
		Actor:     "demo-seed",
		Interfaces: []coordinator.InterfaceSubmission{{
			InterfaceName: "storefront-graphql",
			Protocol:      domain.ProtocolGraphQL,
			RawSpec:       webGraphQL,
		}},
	}); err != nil {
		return err
	}

	now := time.Now().UTC()

	// Simulated OTLP calls are independent of field declarations. Keep
	// both so the demo can show what each source actually establishes.
	deps := []*domain.ServiceDependency{
		{ConsumerServiceID: webBFF.ID, ProducerServiceID: checkout.ID, OperationKey: "POST /checkout", Source: domain.SourceOTLP, CallCount: 142800, ErrorCount: 12, LatencyP99Ms: 95, Confidence: 0.99, LastSeenAt: now},
		{ConsumerServiceID: webBFF.ID, ProducerServiceID: sessionCache.ID, OperationKey: "GET session", Source: domain.SourceOTLP, CallCount: 215000, LatencyP99Ms: 3.2, Confidence: 0.99, LastSeenAt: now},
		{ConsumerServiceID: checkout.ID, ProducerServiceID: orders.ID, OperationKey: "POST /orders", Source: domain.SourceDeclared, Confidence: 1.0, LastSeenAt: now},
		{ConsumerServiceID: checkout.ID, ProducerServiceID: orders.ID, OperationKey: "POST /orders", Source: domain.SourceOTLP, CallCount: 84200, LatencyP99Ms: 78, Confidence: 0.99, LastSeenAt: now},
		{ConsumerServiceID: checkout.ID, ProducerServiceID: orders.ID, OperationKey: "GET /orders/{id}", UsedFields: []string{"id", "status", "total_cents"}, Source: domain.SourceDeclared, Confidence: 1.0, LastSeenAt: now},
		{ConsumerServiceID: checkout.ID, ProducerServiceID: orders.ID, OperationKey: "GET /orders/{id}", Source: domain.SourceOTLP, CallCount: 91500, ErrorCount: 4, LatencyP99Ms: 64, Confidence: 0.99, LastSeenAt: now},
		{ConsumerServiceID: checkout.ID, ProducerServiceID: billing.ID, OperationKey: "POST /charges", Source: domain.SourceOTLP, CallCount: 83900, ErrorCount: 18, LatencyP99Ms: 140, Confidence: 0.98, LastSeenAt: now},
		{ConsumerServiceID: checkout.ID, ProducerServiceID: sessionCache.ID, OperationKey: "HGET cart", Source: domain.SourceOTLP, CallCount: 162000, LatencyP99Ms: 2.8, Confidence: 0.99, LastSeenAt: now},
		{ConsumerServiceID: billing.ID, ProducerServiceID: orders.ID, OperationKey: "GET /orders/{id}", UsedFields: []string{"id", "currency", "total_cents"}, Source: domain.SourceDeclared, Confidence: 1.0, LastSeenAt: now},
		{ConsumerServiceID: billing.ID, ProducerServiceID: orders.ID, OperationKey: "GET /orders/{id}", Source: domain.SourceOTLP, CallCount: 42100, LatencyP99Ms: 55, Confidence: 0.99, LastSeenAt: now},
		{ConsumerServiceID: billing.ID, ProducerServiceID: ordersDB.ID, OperationKey: "INSERT ledger_entries", Source: domain.SourceOTLP, CallCount: 83900, LatencyP99Ms: 12.4, Confidence: 0.99, LastSeenAt: now},
		{ConsumerServiceID: billing.ID, ProducerServiceID: stripeAPI.ID, OperationKey: "POST /v1/charges", Source: domain.SourceOTLP, CallCount: 83900, ErrorCount: 9, LatencyP99Ms: 210, Confidence: 0.99, LastSeenAt: now},
		{ConsumerServiceID: orders.ID, ProducerServiceID: ordersDB.ID, OperationKey: "SELECT orders", Source: domain.SourceOTLP, CallCount: 312000, LatencyP99Ms: 8.5, Confidence: 0.99, LastSeenAt: now},
		{ConsumerServiceID: orders.ID, ProducerServiceID: orderEvents.ID, OperationKey: "publish order-events", Source: domain.SourceOTLP, CallCount: 84200, LatencyP99Ms: 6.1, Confidence: 0.98, LastSeenAt: now},
		{ConsumerServiceID: fulfillment.ID, ProducerServiceID: orders.ID, OperationKey: "orders.v1.OrderService/GetOrder", Source: domain.SourceOTLP, CallCount: 19400, LatencyP99Ms: 22, Confidence: 0.95, LastSeenAt: now},
		{ConsumerServiceID: fulfillment.ID, ProducerServiceID: orderEvents.ID, OperationKey: "consume order-events", Source: domain.SourceStatic, Confidence: 0.95, LastSeenAt: now},
	}
	for _, d := range deps {
		if err := st.UpsertDependency(ctx, d); err != nil {
			return err
		}
	}

	// Observed server operations (including 1 shadow endpoint + 1 SLO breach on POST /orders)
	obs := []*domain.ObservedOperation{
		{ServiceID: orders.ID, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/{id}", CallCount: 133600, ErrorCount: 4, LatencyP50Ms: 18, LatencyP95Ms: 42, LatencyP99Ms: 64, LastSeenAt: now},
		{ServiceID: orders.ID, Protocol: domain.ProtocolOpenAPI, OperationKey: "POST /orders", CallCount: 84200, ErrorCount: 11, LatencyP50Ms: 45, LatencyP95Ms: 110, LatencyP99Ms: 185, LastSeenAt: now},
		{ServiceID: orders.ID, Protocol: domain.ProtocolOpenAPI, OperationKey: "POST /orders/internal-replay", CallCount: 640, ErrorCount: 0, LatencyP99Ms: 32, LastSeenAt: now},
		{ServiceID: orders.ID, Protocol: domain.ProtocolGRPC, OperationKey: "orders.v1.OrderService/GetOrder", CallCount: 19400, LatencyP99Ms: 22, LastSeenAt: now},
		{ServiceID: billing.ID, Protocol: domain.ProtocolOpenAPI, OperationKey: "POST /charges", CallCount: 83900, ErrorCount: 18, LatencyP99Ms: 140, LastSeenAt: now},
	}
	for _, o := range obs {
		if err := st.RecordObservedOperation(ctx, o); err != nil {
			return err
		}
	}

	// Open one realistic pending atomic ChangeSet (removes currency and retires a legacy endpoint)
	breakingHTTP := `openapi: 3.0.3
info:
  title: Orders HTTP API
  version: "2.0.0"
paths:
  /orders/{id}:
    get:
      summary: Fetch an order by ID
      parameters:
        - name: id
          in: path
          required: true
          schema: { type: string }
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                required: [id, customer_id, total_cents, status]
                properties:
                  id: { type: string }
                  customer_id: { type: string }
                  total_cents: { type: integer }
                  status: { type: string, enum: [pending, paid, shipped] }
  /orders:
    post:
      summary: Create a new order
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [customer_id, items]
              properties:
                customer_id: { type: string }
                items: { type: array, items: { type: string } }
      responses:
        "201":
          description: Created
          content:
            application/json:
              schema:
                type: object
                required: [id, status]
                properties:
                  id: { type: string }
                  status: { type: string }
`
	if _, err := coord.Publish(ctx, coordinator.PublishInput{
		ServiceID:   orders.ID,
		Title:       "Drop currency field & retire legacy-export",
		Description: "Billing will handle currency conversion. GET /orders/{id} will no longer return currency.",
		SourceRef:   "PR#412",
		Actor:       "evan",
		Interfaces: []coordinator.InterfaceSubmission{{
			InterfaceName: "orders-http",
			Protocol:      domain.ProtocolOpenAPI,
			RawSpec:       breakingHTTP,
			Guarantees:    &domain.ServiceGuarantees{LatencyP99Ms: &p99Orders, AvailabilityPct: &avail, AuthScheme: "bearer", Idempotent: &idem},
		}},
	}); err != nil {
		return err
	}

	// Seed 2 realistic demo repositories linked to the demo teams with recent sync summaries.
	syncedCommerce := now.Add(-2 * time.Minute)
	syncedPayments := now.Add(-6 * time.Minute)
	commerceRepo := &domain.Repo{
		Name:                "acme/commerce-platform",
		GitURL:              "https://github.com/acme/commerce-platform.git",
		DefaultBranch:       "main",
		OwnerTeamID:         commerce.ID,
		SpecPaths:           []string{"services/orders-api", "services/checkout-svc", "services/fulfillment-worker"},
		SyncEnabled:         false,
		PollIntervalSeconds: 3600,
		LastSyncedAt:        &syncedCommerce,
		LastSyncedCommit:    "a4f9c21d8b7e3c10",
		LastSyncSummary: &domain.SyncReport{
			RepoName:             "acme/commerce-platform",
			CommitSHA:            "a4f9c21d8b7e3c10",
			ServicesDiscovered:   []string{"orders-api", "checkout-svc", "fulfillment-worker"},
			SpecsFound:           2,
			ContractsPublished:   2,
			ChangeSetsCreated:    1,
			DependenciesInferred: 3,
			CodeOwnersFound:      4,
			SyncedAt:             syncedCommerce,
		},
	}
	paymentsRepo := &domain.Repo{
		Name:                "acme/payments-and-storefront",
		GitURL:              "https://github.com/acme/payments-and-storefront.git",
		DefaultBranch:       "main",
		OwnerTeamID:         payments.ID,
		SpecPaths:           []string{"services/billing-svc", "apps/web-bff"},
		SyncEnabled:         false,
		PollIntervalSeconds: 3600,
		LastSyncedAt:        &syncedPayments,
		LastSyncedCommit:    "7e2b910f44d18a9e",
		LastSyncSummary: &domain.SyncReport{
			RepoName:             "acme/payments-and-storefront",
			CommitSHA:            "7e2b910f44d18a9e",
			ServicesDiscovered:   []string{"billing-svc", "web-bff"},
			SpecsFound:           2,
			ContractsPublished:   2,
			ChangeSetsCreated:    0,
			DependenciesInferred: 2,
			CodeOwnersFound:      3,
			SyncedAt:             syncedPayments,
		},
	}
	for _, r := range []*domain.Repo{commerceRepo, paymentsRepo} {
		if err := st.CreateRepo(ctx, r); err != nil {
			return err
		}
	}
	return nil
}
