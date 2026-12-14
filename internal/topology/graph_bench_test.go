package topology_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

// Keep setup outside the measured loop. Counting operations must not require
// loading the full raw specs or paging through every open proposal.
func BenchmarkBuildServiceGraph(b *testing.B) {
	ctx := b.Context()
	check := func(err error) {
		b.Helper()
		if err != nil {
			b.Fatal(err)
		}
	}
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	check(err)
	defer st.Close()
	const total = 650
	document := strings.Repeat("x", 64<<10)
	ops := make([]domain.Operation, 50)
	for i := range ops {
		ops[i].Key = fmt.Sprintf("GET /items/%d", i)
	}
	for i := range total {
		svc := &domain.Service{Name: fmt.Sprintf("service-%04d", i)}
		check(st.CreateService(ctx, svc))
		iface := &domain.ServiceInterface{ServiceID: svc.ID, Protocol: domain.ProtocolOpenAPI, Name: "api"}
		check(st.CreateInterface(ctx, iface))
		contract := &domain.Contract{InterfaceID: iface.ID, ServiceID: svc.ID, Protocol: iface.Protocol, Version: "1.0.0", Operations: ops, RawSpec: document}
		check(st.CreateContract(ctx, contract))
		iface.ActiveContractID = contract.ID
		check(st.UpdateInterface(ctx, iface))
		check(st.CreateChangeSet(ctx, &domain.ChangeSet{ServiceID: svc.ID, Title: "pending"}))
	}
	graph := topology.NewGraphBuilder(st)
	b.ReportAllocs()
	for b.Loop() {
		g, err := graph.BuildServiceGraph(ctx, "", "")
		check(err)
		if len(g.Nodes) != total {
			b.Fatalf("got %d nodes, want %d", len(g.Nodes), total)
		}
		for _, n := range g.Nodes {
			if !n.HasPendingBreaking || n.OperationCount != len(ops) {
				b.Fatalf("incomplete node: %+v", n)
			}
		}
	}
}
