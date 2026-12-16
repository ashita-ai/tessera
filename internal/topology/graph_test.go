package topology_test

import (
	"context"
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
			Confidence:        0.9,
		},
		{
			ConsumerServiceID: checkout.ID,
			ProducerServiceID: orders.ID,
			OperationKey:      "GET /orders/{id}",
			Source:            domain.SourceDeclared,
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
