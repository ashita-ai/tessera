package topology_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

// Hold the average degree constant as the catalog grows. Checking live
// endpoints should scale with dependencies, not all possible service pairs.
func BenchmarkDrift(b *testing.B) {
	for _, size := range []int{150, 1500} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			ctx := b.Context()
			must := func(err error) {
				b.Helper()
				if err != nil {
					b.Fatal(err)
				}
			}
			st, err := sqlstore.Open(ctx, "sqlite://:memory:")
			must(err)
			defer st.Close()
			ops := make([]domain.Operation, 8)
			for i := range ops {
				ops[i].Key = fmt.Sprintf("Query.item%d", i)
			}
			ids := make([]string, size)
			for i := range ids {
				s := &domain.Service{Name: fmt.Sprintf("service-%04d", i)}
				must(st.CreateService(ctx, s))
				ids[i] = s.ID
				iface := &domain.ServiceInterface{ServiceID: s.ID, Name: "public", Protocol: domain.ProtocolGraphQL}
				must(st.CreateInterface(ctx, iface))
				c := &domain.Contract{ServiceID: s.ID, InterfaceID: iface.ID, Protocol: iface.Protocol, Version: "1.0.0", Operations: ops}
				must(st.CreateContract(ctx, c))
				iface.ActiveContractID = c.ID
				must(st.UpdateInterface(ctx, iface))
			}
			for i, producer := range ids {
				consumer := ids[(i+1)%size]
				observed := ops[i%2].Key
				must(st.UpsertDependency(ctx, &domain.ServiceDependency{
					ConsumerServiceID: consumer, ProducerServiceID: producer, OperationKey: ops[0].Key, Source: domain.SourceDeclared,
				}))
				must(st.UpsertDependency(ctx, &domain.ServiceDependency{
					ConsumerServiceID: consumer, ProducerServiceID: producer, OperationKey: observed, Source: domain.SourceOTLP, CallCount: 1,
				}))
				must(st.RecordObservedOperation(ctx, &domain.ObservedOperation{
					ServiceID: producer, OperationKey: observed, Protocol: domain.ProtocolGraphQL, CallCount: 1,
				}))
			}
			drift := topology.NewDriftAnalyzer(st, time.Hour)
			for _, view := range []struct {
				name, id string
				want     int
			}{{"workspace", "", size / 2}, {"service", ids[1], 1}} {
				b.Run(view.name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						report, err := drift.Analyze(ctx, view.id)
						if err != nil {
							b.Fatal(err)
						}
						if len(report.Findings) != view.want || report.Counts[string(domain.DriftUndeclaredConsumer)] != view.want {
							b.Fatalf("got %v, want %d undeclared calls", report.Counts, view.want)
						}
					}
				})
			}
		})
	}
}
