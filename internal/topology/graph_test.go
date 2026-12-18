package topology_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

func TestGraphAndBlastRadiusCrossRepoProvenance(t *testing.T) {
	ctx := context.Background()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	teamA := &domain.Team{Name: "Fulfillment"}
	teamB := &domain.Team{Name: "Storefront"}
	for _, tm := range []*domain.Team{teamA, teamB} {
		if err := st.CreateTeam(ctx, tm); err != nil {
			t.Fatal(err)
		}
	}

	orders := &domain.Service{
		Name:        "orders",
		Environment: "production",
		OwnerTeamID: teamA.ID,
		RepoURL:     "https://github.com/example/orders-repo",
		RepoPath:    "services/orders",
	}
	checkout := &domain.Service{
		Name:        "checkout",
		Environment: "production",
		OwnerTeamID: teamB.ID,
		RepoURL:     "https://github.com/example/checkout-repo",
		RepoPath:    "apps/checkout",
	}
	sameRepoWorker := &domain.Service{
		Name:        "orders-worker",
		Environment: "production",
		OwnerTeamID: teamA.ID,
		RepoURL:     "https://github.com/example/orders-repo",
		RepoPath:    "workers/orders",
	}
	for _, svc := range []*domain.Service{orders, checkout, sameRepoWorker} {
		if err := st.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}

	// Cross-repo edges (static + declared) with call sites.
	for _, dep := range []*domain.ServiceDependency{
		{
			ConsumerServiceID: checkout.ID,
			ProducerServiceID: orders.ID,
			OperationKey:      "GET /orders/{id}",
			Source:            domain.SourceStatic,
			Status:            domain.DepActive,
			CallSite:          "src/orders.ts:14",
			CallCount:         50, ErrorCount: 3, LatencyP99Ms: 112,
			Confidence: 0.9,
		},
		{
			ConsumerServiceID: checkout.ID,
			ProducerServiceID: orders.ID,
			OperationKey:      "GET /orders/{id}",
			Source:            domain.SourceDeclared,
			CallCount:         60,
			Status:            domain.DepActive,
			Confidence:        1.0,
		},
		{
			ConsumerServiceID: sameRepoWorker.ID,
			ProducerServiceID: orders.ID,
			OperationKey:      "GET /orders/{id}",
			Source:            domain.SourceStatic,
			Status:            domain.DepActive,
			CallSite:          "workers/orders/poll.go:22",
			Confidence:        0.9,
		},
	} {
		if err := st.UpsertDependency(ctx, dep); err != nil {
			t.Fatal(err)
		}
	}

	gb := topology.NewGraphBuilder(st)
	graph, err := gb.BuildServiceGraph(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}

	nodeByName := map[string]topology.GraphNode{}
	for _, n := range graph.Nodes {
		nodeByName[n.Name] = n
	}
	if nodeByName["checkout"].RepoURL != checkout.RepoURL || nodeByName["checkout"].RepoPath != checkout.RepoPath {
		t.Fatalf("missing repo provenance on GraphNode: %+v", nodeByName["checkout"])
	}

	edgeByConsumer := map[string]topology.GraphEdge{}
	for _, e := range graph.Edges {
		edgeByConsumer[e.ConsumerName] = e
	}
	if !edgeByConsumer["checkout"].CrossRepo {
		t.Fatalf("expected CrossRepo=true for checkout -> orders, got %+v", edgeByConsumer["checkout"])
	}
	if edgeByConsumer["orders-worker"].CrossRepo {
		t.Fatalf("expected CrossRepo=false for same-repo orders-worker -> orders, got %+v", edgeByConsumer["orders-worker"])
	}
	if e := edgeByConsumer["checkout"]; e.TotalCalls != 0 || e.TotalErrors != 0 || e.MaxLatencyP99 != 0 {
		t.Fatalf("declaration and scan counters presented as observed: %+v", e)
	}
	hasCallSite := false
	for _, op := range edgeByConsumer["checkout"].Operations {
		if op.CallSite == "src/orders.ts:14" {
			hasCallSite = true
		}
	}
	if !hasCallSite {
		t.Fatalf("expected OperationEdgeStat.CallSite on checkout edge, got %+v", edgeByConsumer["checkout"].Operations)
	}

	br, err := gb.BlastRadius(ctx, orders.ID, "GET /orders/{id}", 2)
	if err != nil {
		t.Fatal(err)
	}
	hopByName := map[string]topology.BlastRadiusHop{}
	for _, h := range br.ImpactedServices {
		hopByName[h.ServiceName] = h
	}
	checkoutHop := hopByName["checkout"]
	if checkoutHop.ObservedCalls != 0 || br.TotalObservedCalls != 0 {
		t.Fatal("non-OTLP source inflated blast radius")
	}
	if checkoutHop.RepoURL != checkout.RepoURL || checkoutHop.RepoPath != checkout.RepoPath || checkoutHop.Environment != "production" {
		t.Fatalf("missing repo/env provenance on BlastRadiusHop: %+v", checkoutHop)
	}
	if !slices.Equal(checkoutHop.CallSites, []string{"src/orders.ts:14"}) {
		t.Fatalf("expected CallSites [src/orders.ts:14], got %v", checkoutHop.CallSites)
	}
	if !slices.Equal(checkoutHop.Sources, []string{"declared", "static"}) {
		t.Fatalf("expected Sources [declared static], got %v", checkoutHop.Sources)
	}
}

func TestGraphNodeStaticImpactAndExposedOpCounts(t *testing.T) {
	ctx := context.Background()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	team := &domain.Team{Name: "Platform"}
	if err := st.CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}

	// Code-only producer with 0 interfaces, exposing HTTP + Workflow + Activity + Topic + Queue routes.
	worker := &domain.Service{
		Name:        "worker",
		Environment: "production",
		OwnerTeamID: team.ID,
		RuntimeNeeds: &domain.RuntimeNeeds{
			ExposedRoutes: []string{
				"GET /health",
				"WORKFLOW resize_volume",
				"ACTIVITY verify_disk",
				"TOPIC volume.resized",
				"QUEUE volume-retries",
			},
		},
	}
	gateway := &domain.Service{
		Name:        "gateway",
		Environment: "production",
		OwnerTeamID: team.ID,
		RuntimeNeeds: &domain.RuntimeNeeds{
			ExposedRoutes: []string{"POST /volumes/resize"},
		},
	}
	scheduler := &domain.Service{
		Name:        "scheduler",
		Environment: "production",
		OwnerTeamID: team.ID,
	}
	db := &domain.Service{
		Name:        "postgres",
		Environment: "production",
		OwnerTeamID: team.ID,
		Kind:        domain.NodeDatabase,
	}
	for _, svc := range []*domain.Service{worker, gateway, scheduler, db} {
		if err := st.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}

	for _, dep := range []*domain.ServiceDependency{
		// gateway -> worker: 2 non-wildcard ops + 1 wildcard
		{ConsumerServiceID: gateway.ID, ProducerServiceID: worker.ID, OperationKey: "WORKFLOW resize_volume", Source: domain.SourceStatic, Status: domain.DepActive, Confidence: 0.9},
		{ConsumerServiceID: gateway.ID, ProducerServiceID: worker.ID, OperationKey: "TOPIC volume.resized", Source: domain.SourceStatic, Status: domain.DepActive, Confidence: 0.9},
		{ConsumerServiceID: gateway.ID, ProducerServiceID: worker.ID, OperationKey: "*", Source: domain.SourceDeclared, Status: domain.DepActive, Confidence: 1.0},
		// scheduler -> worker: 1 non-wildcard op
		{ConsumerServiceID: scheduler.ID, ProducerServiceID: worker.ID, OperationKey: "QUEUE volume-retries", Source: domain.SourceStatic, Status: domain.DepActive, Confidence: 0.9},
		// worker -> db: 1 wildcard dependency
		{ConsumerServiceID: worker.ID, ProducerServiceID: db.ID, OperationKey: "*", Source: domain.SourceStatic, Status: domain.DepActive, Confidence: 0.8},
	} {
		if err := st.UpsertDependency(ctx, dep); err != nil {
			t.Fatal(err)
		}
	}

	gb := topology.NewGraphBuilder(st)
	graph, err := gb.BuildServiceGraph(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}

	byName := map[string]topology.GraphNode{}
	for _, n := range graph.Nodes {
		byName[n.Name] = n
	}

	w := byName["worker"]
	if w.InterfaceCount != 0 || w.OperationCount != 0 {
		t.Errorf("expected published contract counts 0/0, got interface=%d op=%d", w.InterfaceCount, w.OperationCount)
	}
	if w.ConsumerCount != 2 {
		t.Errorf("worker ConsumerCount=%d, want 2", w.ConsumerCount)
	}
	if w.DependencyCount != 1 {
		t.Errorf("worker DependencyCount=%d, want 1", w.DependencyCount)
	}
	if w.IncomingOpCount != 3 {
		t.Errorf("worker IncomingOpCount=%d, want 3 (non-wildcard links only)", w.IncomingOpCount)
	}
	if w.ExposedRouteCount != 5 {
		t.Errorf("worker ExposedRouteCount=%d, want 5", w.ExposedRouteCount)
	}
	if w.WorkflowCount != 2 {
		t.Errorf("worker WorkflowCount=%d, want 2 (WORKFLOW + ACTIVITY)", w.WorkflowCount)
	}
	if w.TopicCount != 2 {
		t.Errorf("worker TopicCount=%d, want 2 (TOPIC + QUEUE)", w.TopicCount)
	}

	gw := byName["gateway"]
	if gw.ConsumerCount != 0 || gw.DependencyCount != 1 || gw.IncomingOpCount != 0 || gw.ExposedRouteCount != 1 || gw.WorkflowCount != 0 || gw.TopicCount != 0 {
		t.Errorf("unexpected gateway node counts: %+v", gw)
	}

	dbNode := byName["postgres"]
	if dbNode.ConsumerCount != 1 || dbNode.DependencyCount != 0 || dbNode.IncomingOpCount != 0 {
		t.Errorf("wildcard edge to db must count consumer=1 and incoming_op=0, got %+v", dbNode)
	}

	// Verify JSON field names and omitempty behavior on workflow_count / topic_count.
	rawWorker, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var workerMap map[string]any
	if err := json.Unmarshal(rawWorker, &workerMap); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]float64{
		"consumer_count":      2,
		"dependency_count":    1,
		"incoming_op_count":   3,
		"exposed_route_count": 5,
		"workflow_count":      2,
		"topic_count":         2,
	} {
		if got, ok := workerMap[k].(float64); !ok || got != want {
			t.Errorf("worker JSON %q=%v, want %v", k, workerMap[k], want)
		}
	}

	rawGW, err := json.Marshal(gw)
	if err != nil {
		t.Fatal(err)
	}
	var gwMap map[string]any
	if err := json.Unmarshal(rawGW, &gwMap); err != nil {
		t.Fatal(err)
	}
	if _, present := gwMap["workflow_count"]; present {
		t.Errorf("expected workflow_count to be omitted when 0, got %v", gwMap["workflow_count"])
	}
	if _, present := gwMap["topic_count"]; present {
		t.Errorf("expected topic_count to be omitted when 0, got %v", gwMap["topic_count"])
	}
}
