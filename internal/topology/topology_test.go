package topology_test

import (
	"context"
	"testing"
	"time"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

func strAttr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func TestOTLPTopologyBlastRadiusAndDrift(t *testing.T) {
	ctx := context.Background()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	team := &domain.Team{Name: "Commerce"}
	if err := st.CreateTeam(ctx, team); err != nil {
		t.Fatalf("create team: %v", err)
	}
	orders := &domain.Service{Name: "orders-api", OwnerTeamID: team.ID}
	if err := st.CreateService(ctx, orders); err != nil {
		t.Fatalf("create orders: %v", err)
	}
	iface := &domain.ServiceInterface{ServiceID: orders.ID, Name: "http", Protocol: domain.ProtocolOpenAPI}
	if err := st.CreateInterface(ctx, iface); err != nil {
		t.Fatalf("create iface: %v", err)
	}
	p99Budget := 50.0
	contract := &domain.Contract{
		InterfaceID: iface.ID,
		ServiceID:   orders.ID,
		Version:     "1.0.0",
		Protocol:    domain.ProtocolOpenAPI,
		RawSpec:     "openapi: 3.0.3",
		SpecHash:    "h1",
		Operations: []domain.Operation{
			{Key: "GET /orders/{id}", Method: "GET", Path: "/orders/{id}"},
			{Key: "DELETE /orders/legacy", Method: "DELETE", Path: "/orders/legacy"}, // zombie!
		},
		Guarantees:      &domain.ServiceGuarantees{LatencyP99Ms: &p99Budget},
		PublishedByTeam: team.ID,
	}
	if err := st.CreateContract(ctx, contract); err != nil {
		t.Fatalf("create contract: %v", err)
	}
	iface.ActiveContractID = contract.ID
	if err := st.UpdateInterface(ctx, iface); err != nil {
		t.Fatalf("update iface: %v", err)
	}

	// Build a real OTLP trace batch:
	//   web-bff (CLIENT) -> checkout-svc (SERVER+CLIENT) -> orders-api (SERVER: GET /orders/123 taking 120ms -> SLO breach!)
	//   checkout-svc also calls undocumented POST /orders/debug on orders-api -> shadow endpoint!
	now := uint64(time.Now().UnixNano())
	req := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{
			{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "web-bff")}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
					{
						SpanId:            []byte{1, 1, 1, 1, 1, 1, 1, 1},
						Kind:              tracepb.Span_SPAN_KIND_CLIENT,
						Name:              "POST /checkout",
						StartTimeUnixNano: now - 200_000_000,
						EndTimeUnixNano:   now,
						Attributes:        []*commonpb.KeyValue{strAttr("http.request.method", "POST"), strAttr("http.route", "/checkout")},
					},
				}}},
			},
			{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "checkout-svc")}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
					{
						SpanId:            []byte{2, 2, 2, 2, 2, 2, 2, 2},
						ParentSpanId:      []byte{1, 1, 1, 1, 1, 1, 1, 1},
						Kind:              tracepb.Span_SPAN_KIND_SERVER,
						Name:              "POST /checkout",
						StartTimeUnixNano: now - 180_000_000,
						EndTimeUnixNano:   now,
						Attributes:        []*commonpb.KeyValue{strAttr("http.request.method", "POST"), strAttr("http.route", "/checkout")},
					},
					{
						SpanId:            []byte{3, 3, 3, 3, 3, 3, 3, 3},
						ParentSpanId:      []byte{2, 2, 2, 2, 2, 2, 2, 2},
						Kind:              tracepb.Span_SPAN_KIND_CLIENT,
						Name:              "GET /orders/{id}",
						StartTimeUnixNano: now - 150_000_000,
						EndTimeUnixNano:   now - 30_000_000,
						Attributes:        []*commonpb.KeyValue{strAttr("http.request.method", "GET"), strAttr("url.path", "/orders/123")},
					},
					{
						SpanId:            []byte{4, 4, 4, 4, 4, 4, 4, 4},
						ParentSpanId:      []byte{2, 2, 2, 2, 2, 2, 2, 2},
						Kind:              tracepb.Span_SPAN_KIND_CLIENT,
						Name:              "POST /orders/debug",
						StartTimeUnixNano: now - 20_000_000,
						EndTimeUnixNano:   now - 10_000_000,
						Attributes:        []*commonpb.KeyValue{strAttr("http.request.method", "POST"), strAttr("http.route", "/orders/debug")},
					},
				}}},
			},
			{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "orders-api")}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
					{
						SpanId:            []byte{5, 5, 5, 5, 5, 5, 5, 5},
						ParentSpanId:      []byte{3, 3, 3, 3, 3, 3, 3, 3},
						Kind:              tracepb.Span_SPAN_KIND_SERVER,
						Name:              "GET /orders/123",
						StartTimeUnixNano: now - 150_000_000,
						EndTimeUnixNano:   now - 30_000_000, // 120ms > 50ms SLO!
						Attributes:        []*commonpb.KeyValue{strAttr("http.request.method", "GET"), strAttr("url.path", "/orders/123")},
					},
					{
						SpanId:            []byte{6, 6, 6, 6, 6, 6, 6, 6},
						ParentSpanId:      []byte{4, 4, 4, 4, 4, 4, 4, 4},
						Kind:              tracepb.Span_SPAN_KIND_SERVER,
						Name:              "POST /orders/debug",
						StartTimeUnixNano: now - 20_000_000,
						EndTimeUnixNano:   now - 10_000_000,
						Attributes:        []*commonpb.KeyValue{strAttr("http.request.method", "POST"), strAttr("http.route", "/orders/debug")},
					},
				}}},
			},
		},
	}

	rx := topology.NewOTLPReceiver(st)
	summary, err := rx.IngestRequest(ctx, req)
	if err != nil {
		t.Fatalf("ingest otlp: %v", err)
	}
	if summary.ServicesDiscovered != 2 || summary.EdgesRecorded != 3 {
		t.Fatalf("unexpected ingest summary: %+v", summary)
	}

	// Graph & transitive blast radius: changing orders-api impacts checkout-svc (depth 1) AND web-bff (depth 2)!
	gb := topology.NewGraphBuilder(st)
	graph, err := gb.BuildServiceGraph(ctx, "", "")
	if err != nil {
		t.Fatalf("build graph: %v", err)
	}
	if len(graph.Nodes) != 3 || len(graph.Edges) != 2 {
		t.Fatalf("expected 3 nodes & 2 edges, got %d nodes, %d edges", len(graph.Nodes), len(graph.Edges))
	}

	br, err := gb.BlastRadius(ctx, orders.ID, "", 5)
	if err != nil {
		t.Fatalf("blast radius: %v", err)
	}
	if br.TotalServices != 2 {
		t.Fatalf("expected 2 impacted services (direct + transitive), got %+v", br)
	}
	if br.ImpactedServices[0].ServiceName != "checkout-svc" || br.ImpactedServices[0].Depth != 1 {
		t.Fatalf("expected checkout-svc at depth 1, got %+v", br.ImpactedServices[0])
	}
	if br.ImpactedServices[1].ServiceName != "web-bff" || br.ImpactedServices[1].Depth != 2 {
		t.Fatalf("expected web-bff at depth 2, got %+v", br.ImpactedServices[1])
	}

	// Drift report on orders-api should catch:
	// - shadow_operation (POST /orders/debug)
	// - zombie_operation (DELETE /orders/legacy)
	// - undeclared_consumer (checkout-svc)
	// - slo_breach (120ms > 50ms p99)
	drift, err := topology.NewDriftAnalyzer(st, 30*24*time.Hour).Analyze(ctx, orders.ID)
	if err != nil {
		t.Fatalf("analyze drift: %v", err)
	}
	for _, kind := range []domain.DriftFindingKind{
		domain.DriftShadowOperation,
		domain.DriftZombieOperation,
		domain.DriftUndeclaredConsumer,
		domain.DriftSLOBreach,
	} {
		if drift.Counts[string(kind)] == 0 {
			t.Errorf("expected drift finding %s, got report: %+v", kind, drift)
		}
	}
}

func TestOTLPInfraAutoDiscoveryWithoutTeams(t *testing.T) {
	ctx := context.Background()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	now := uint64(time.Now().UnixNano())
	req := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "orders-api")}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
				{
					SpanId:            []byte{1, 0, 0, 0, 0, 0, 0, 1},
					Kind:              tracepb.Span_SPAN_KIND_CLIENT,
					Name:              "SELECT orders",
					StartTimeUnixNano: now - 12_000_000,
					EndTimeUnixNano:   now,
					Attributes: []*commonpb.KeyValue{
						strAttr("db.system", "postgresql"),
						strAttr("db.name", "orders"),
						strAttr("db.operation", "SELECT"),
						strAttr("db.sql.table", "orders"),
					},
				},
				{
					SpanId:            []byte{1, 0, 0, 0, 0, 0, 0, 2},
					Kind:              tracepb.Span_SPAN_KIND_CLIENT,
					Name:              "publish order-events",
					StartTimeUnixNano: now - 8_000_000,
					EndTimeUnixNano:   now,
					Attributes: []*commonpb.KeyValue{
						strAttr("messaging.system", "kafka"),
						strAttr("messaging.destination.name", "order-events"),
						strAttr("messaging.operation", "publish"),
					},
				},
				{
					SpanId:            []byte{1, 0, 0, 0, 0, 0, 0, 3},
					Kind:              tracepb.Span_SPAN_KIND_CLIENT,
					Name:              "POST /v1/charges",
					StartTimeUnixNano: now - 85_000_000,
					EndTimeUnixNano:   now,
					Attributes: []*commonpb.KeyValue{
						strAttr("server.address", "api.stripe.com"),
						strAttr("http.request.method", "POST"),
						strAttr("http.route", "/v1/charges"),
					},
				},
			}}},
		}},
	}

	rx := topology.NewOTLPReceiver(st)
	summary, err := rx.IngestRequest(ctx, req)
	if err != nil {
		t.Fatalf("ingest infra otlp: %v", err)
	}
	if summary.ServicesDiscovered != 4 || summary.EdgesRecorded != 3 {
		t.Fatalf("expected 4 nodes discovered and 3 edges recorded, got %+v", summary)
	}

	// Verify ZERO fake teams were created!
	teams, err := st.ListTeams(ctx)
	if err != nil || len(teams) != 0 {
		t.Fatalf("expected 0 teams created by OTLP auto-discovery, got %d", len(teams))
	}

	// Verify graph nodes carry accurate NodeKind values
	gb := topology.NewGraphBuilder(st)
	g, err := gb.BuildServiceGraph(ctx, "", "")
	if err != nil {
		t.Fatalf("build graph: %v", err)
	}
	nodeKinds := map[string]domain.NodeKind{}
	for _, n := range g.Nodes {
		nodeKinds[n.Name] = n.Kind
	}
	for name, want := range map[string]domain.NodeKind{
		"orders-api":        domain.NodeService,
		"postgresql:orders": domain.NodeDatabase,
		"kafka:order-events": domain.NodeQueue,
		"api.stripe.com":    domain.NodeExternal,
	} {
		if nodeKinds[name] != want {
			t.Errorf("expected node %q kind=%s, got %q (all=%+v)", name, want, nodeKinds[name], nodeKinds)
		}
	}

	// Verify edge operation & latency were recorded
	edgeOps := map[string]string{}
	for _, e := range g.Edges {
		if len(e.Operations) > 0 {
			edgeOps[e.ConsumerName+"->"+e.ProducerName] = e.Operations[0].OperationKey
		}
	}
	if edgeOps["orders-api->postgresql:orders"] != "SELECT orders" {
		t.Errorf("expected DB op 'SELECT orders', got %q", edgeOps["orders-api->postgresql:orders"])
	}
	if edgeOps["orders-api->kafka:order-events"] != "publish order-events" {
		t.Errorf("expected queue op 'publish order-events', got %q", edgeOps["orders-api->kafka:order-events"])
	}
	if edgeOps["orders-api->api.stripe.com"] != "POST /v1/charges" {
		t.Errorf("expected external op 'POST /v1/charges', got %q", edgeOps["orders-api->api.stripe.com"])
	}
}
