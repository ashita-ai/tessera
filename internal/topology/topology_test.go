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
		PublishedAt:     time.Now().Add(-35 * 24 * time.Hour),
		PublishedByTeam: team.ID,
	}
	if err := st.CreateContract(ctx, contract); err != nil {
		t.Fatalf("create contract: %v", err)
	}
	iface.ActiveContractID = contract.ID
	if err := st.UpdateInterface(ctx, iface); err != nil {
		t.Fatalf("update iface: %v", err)
	}

	// The service has emitted HTTP telemetry since before the 30-day window.
	old := time.Now().Add(-31 * 24 * time.Hour)
	if err := st.RecordObservedOperation(ctx, &domain.ObservedOperation{
		ServiceID: orders.ID, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/old",
		CallCount: 1, FirstSeenAt: old, LastSeenAt: old,
	}); err != nil {
		t.Fatal(err)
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

	filtered, err := gb.BlastRadius(ctx, orders.ID, "GET /orders/{id}", 1)
	if err != nil || filtered.TotalServices != 1 || filtered.TotalObservedCalls != 1 {
		t.Fatalf("expected concrete orders path to match its contract: %+v, %v", filtered, err)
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
		"orders-api":         domain.NodeService,
		"postgresql:orders":  domain.NodeDatabase,
		"kafka:order-events": domain.NodeQueue,
		"api.stripe.com":     domain.NodeExternal,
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

func TestRouteSpecificity(t *testing.T) {
	contracted := map[string]domain.Operation{
		"GET /orders/{id}": {}, "GET /orders/export": {}, "GET /{resource}/{id}": {},
	}
	for raw, want := range map[string]string{
		"GET /orders/42":       "GET /orders/{id}",
		"GET /orders/export":   "GET /orders/export",
		"POST /orders/42":      "",
		"GET /orders/42/debug": "",
	} {
		if got := topology.MatchContractOp(raw, contracted); got != want {
			t.Errorf("%s: got %q, want %q", raw, got, want)
		}
	}
}

func TestOTLPCorrelationUsesTraceAndSpan(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	resource := func(name string, span *tracepb.Span) *tracepb.ResourceSpans {
		return &tracepb.ResourceSpans{
			Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", name)}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span}}},
		}
	}
	req := &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{
		resource("billing", &tracepb.Span{TraceId: []byte{1}, SpanId: []byte{2}, Kind: tracepb.Span_SPAN_KIND_CLIENT}),
		resource("unrelated", &tracepb.Span{TraceId: []byte{3}, SpanId: []byte{2}, Kind: tracepb.Span_SPAN_KIND_CLIENT}),
		resource("orders", &tracepb.Span{TraceId: []byte{1}, ParentSpanId: []byte{2}, Kind: tracepb.Span_SPAN_KIND_SERVER,
			Name: "GET /orders?token=secret", StartTimeUnixNano: 3, EndTimeUnixNano: 1}),
	}}
	if _, err := topology.NewOTLPReceiver(st).IngestRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	graph, err := topology.NewGraphBuilder(st).BuildServiceGraph(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.Edges) != 1 || graph.Edges[0].ConsumerName != "billing" || graph.Edges[0].MaxLatencyP99 != 0 || graph.Edges[0].Operations[0].OperationKey != "GET /orders" {
		t.Fatalf("bad OTLP edges: %+v", graph.Edges)
	}
}

func TestTeamGraphOnlyIncludesActiveDirectNeighbors(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	owned := &domain.Service{Name: "owned", OwnerTeamID: "blue"}
	neighbor := &domain.Service{Name: "neighbor"}
	other := &domain.Service{Name: "other"}
	rejected := &domain.Service{Name: "rejected"}
	for _, svc := range []*domain.Service{owned, neighbor, other, rejected} {
		if err := st.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	for _, dep := range []*domain.ServiceDependency{
		{ConsumerServiceID: owned.ID, ProducerServiceID: neighbor.ID, CallCount: 5},
		{ConsumerServiceID: neighbor.ID, ProducerServiceID: other.ID, CallCount: 1},
		{ConsumerServiceID: rejected.ID, ProducerServiceID: owned.ID, Status: domain.DepRejected},
	} {
		if err := st.UpsertDependency(ctx, dep); err != nil {
			t.Fatal(err)
		}
	}
	g, err := topology.NewGraphBuilder(st).BuildServiceGraph(ctx, "blue", "")
	if err != nil || len(g.Nodes) != 2 || len(g.Edges) != 1 || g.Edges[0].ProducerName != "neighbor" {
		t.Fatalf("unexpected team graph: %+v, %v", g, err)
	}
}

func TestOperationScopedDeclarations(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	orders := &domain.Service{Name: "orders"}
	billing := &domain.Service{Name: "billing"}
	for _, svc := range []*domain.Service{orders, billing} {
		if err := st.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	upsert := func(op string, source domain.DependencySource, calls int64) {
		t.Helper()
		if err := st.UpsertDependency(ctx, &domain.ServiceDependency{
			ConsumerServiceID: billing.ID, ProducerServiceID: orders.ID, OperationKey: op, Source: source, CallCount: calls, FirstSeenAt: time.Now().Add(-2 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	upsert("GET /orders", domain.SourceDeclared, 0)
	upsert("POST /orders", domain.SourceOTLP, 10)
	upsert("DELETE /orders", domain.SourceDeclared, 0)
	upsert("GET /orders", domain.SourceOTLP, 4)
	drift := topology.NewDriftAnalyzer(st, time.Hour)
	report, err := drift.Analyze(ctx, orders.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 2 {
		t.Fatalf("unexpected drift findings: %+v", report.Findings)
	}
	for _, f := range report.Findings {
		switch f.Kind {
		case domain.DriftUndeclaredConsumer:
			if f.OperationKey != "POST /orders" || f.ObservedCalls != 10 {
				t.Fatalf("wrong operation: %+v", f)
			}
		case domain.DriftStaleDependency:
			if f.OperationKey != "DELETE /orders" {
				t.Fatalf("wrong stale dependency: %+v", f)
			}
		default:
			t.Fatalf("unexpected drift: %+v", f)
		}
	}
	graph, err := topology.NewGraphBuilder(st).BuildServiceGraph(ctx, "", "")
	if err != nil || len(graph.Edges) != 1 || !graph.Edges[0].Undeclared {
		t.Fatalf("graph missed undeclared operation: %+v %v", graph, err)
	}
	upsert("*", domain.SourceDeclared, 0)
	report, err = drift.Analyze(ctx, orders.ID)
	if err != nil || report.Counts[string(domain.DriftUndeclaredConsumer)] != 0 {
		t.Fatalf("wildcard should cover traffic: %+v %v", report, err)
	}
}

func TestZombieRequiresEstablishedContractAndProtocolTelemetry(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	for _, tc := range []struct {
		name                   string
		published, first, last time.Time
		protocol               domain.Protocol
		zombies                int
	}{
		{"new contract", now, old, now, domain.ProtocolOpenAPI, 0},
		{"first trace", old, now, now, domain.ProtocolOpenAPI, 0},
		{"no recent traces", old, old, old, domain.ProtocolOpenAPI, 0},
		{"different protocol", old, old, now, domain.ProtocolGRPC, 0},
		{"full window", old, old, now, domain.ProtocolOpenAPI, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, "sqlite://:memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			svc := &domain.Service{Name: "orders"}
			if err := st.CreateService(ctx, svc); err != nil {
				t.Fatal(err)
			}
			iface := &domain.ServiceInterface{ServiceID: svc.ID, Name: "public", Protocol: domain.ProtocolOpenAPI}
			if err := st.CreateInterface(ctx, iface); err != nil {
				t.Fatal(err)
			}
			c := &domain.Contract{
				ServiceID: svc.ID, InterfaceID: iface.ID, Protocol: iface.Protocol, Version: "1.0.0", PublishedAt: tc.published,
				Operations: []domain.Operation{{Key: "GET /orders"}, {Key: "DELETE /orders"}},
			}
			if err := st.CreateContract(ctx, c); err != nil {
				t.Fatal(err)
			}
			iface.ActiveContractID = c.ID
			if err := st.UpdateInterface(ctx, iface); err != nil {
				t.Fatal(err)
			}
			op := "GET /orders"
			if tc.protocol == domain.ProtocolGRPC {
				op = "orders.Orders/Get"
			}
			if err := st.RecordObservedOperation(ctx, &domain.ObservedOperation{
				ServiceID: svc.ID, Protocol: tc.protocol, OperationKey: op, CallCount: 2, FirstSeenAt: tc.first, LastSeenAt: tc.last,
			}); err != nil {
				t.Fatal(err)
			}
			report, err := topology.NewDriftAnalyzer(st, 24*time.Hour).Analyze(ctx, svc.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got := report.Counts[string(domain.DriftZombieOperation)]; got != tc.zombies {
				t.Fatalf("got %d zombies, wanted %d (%+v)", got, tc.zombies, report.Findings)
			}
		})
	}
}

func TestBlastRadiusIncludesPreContractTraffic(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	orders := &domain.Service{Name: "orders"}
	billing := &domain.Service{Name: "billing"}
	for _, svc := range []*domain.Service{orders, billing} {
		if err := st.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	for op, calls := range map[string]int64{"GET /orders/123": 5, "GET /orders/export": 1} {
		if err := st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: billing.ID, ProducerServiceID: orders.ID, OperationKey: op, CallCount: calls, Source: domain.SourceOTLP}); err != nil {
			t.Fatal(err)
		}
	}
	iface := &domain.ServiceInterface{ServiceID: orders.ID, Name: "public", Protocol: domain.ProtocolOpenAPI}
	if err := st.CreateInterface(ctx, iface); err != nil {
		t.Fatal(err)
	}
	contract := &domain.Contract{
		ServiceID: orders.ID, InterfaceID: iface.ID, Protocol: iface.Protocol, Version: "1.0.0",
		Operations: []domain.Operation{{Key: "GET /orders/{id}"}, {Key: "GET /orders/export"}},
	}
	if err := st.CreateContract(ctx, contract); err != nil {
		t.Fatal(err)
	}
	iface.ActiveContractID = contract.ID
	if err := st.UpdateInterface(ctx, iface); err != nil {
		t.Fatal(err)
	}
	result, err := topology.NewGraphBuilder(st).BlastRadius(ctx, orders.ID, "GET /orders/{id}", 1)
	if err != nil || result.TotalObservedCalls != 5 || result.TotalServices != 1 {
		t.Fatalf("incorrect template matching: %+v %v", result, err)
	}
}
