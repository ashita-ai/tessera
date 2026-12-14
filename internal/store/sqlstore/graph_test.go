package sqlstore

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func TestGraphSummaries(t *testing.T) {
	dbs := map[string]string{"sqlite": "sqlite://:memory:"}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		dbs["postgres"] = testPostgresSchema(t, raw)
	}
	for name, dsn := range dbs {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			st, err := Open(ctx, dsn)
			check(err)
			defer st.Close()
			svc := &domain.Service{Name: "books", Environment: "qa"}
			other := &domain.Service{Name: "books", Environment: "prod"}
			check(st.CreateService(ctx, svc))
			check(st.CreateService(ctx, other))
			// The oldest pending proposal must survive more than a full page of
			// newer reviews, including when the graph filters by environment.
			check(st.CreateChangeSet(ctx, &domain.ChangeSet{ServiceID: svc.ID}))
			for range 501 {
				check(st.CreateChangeSet(ctx, &domain.ChangeSet{ServiceID: other.ID}))
			}
			for i, protocol := range []domain.Protocol{domain.ProtocolOpenAPI, domain.ProtocolGRPC, domain.ProtocolOpenAPI} {
				iface := &domain.ServiceInterface{ServiceID: svc.ID, Name: fmt.Sprint("api", i), Protocol: protocol}
				check(st.CreateInterface(ctx, iface))
				if i == 2 {
					continue
				} // unpublished
				contract := &domain.Contract{ServiceID: svc.ID, InterfaceID: iface.ID, Protocol: protocol, Version: "1.0.0"}
				if i == 0 {
					contract.Operations = []domain.Operation{{Key: "GET /books"}, {Key: "POST /books"}}
				}
				check(st.CreateContract(ctx, contract))
				iface.ActiveContractID = contract.ID
				check(st.UpdateInterface(ctx, iface))
			}
			for _, key := range []string{"GET /books", "POST /books"} {
				check(st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: svc.ID, Protocol: domain.ProtocolOpenAPI, OperationKey: key, CallCount: 4, ErrorCount: 1}))
			}
			snapshot := store.DiscoverySnapshot{Origin: store.KubernetesOrigin, Bindings: map[domain.KubernetesResource]string{}}
			for _, alias := range []string{"books", "shop", "catalog"} {
				snapshot.Bindings[domain.KubernetesResource{Namespace: "qa", Kind: "Service", Name: alias}] = svc.ID
			}
			check(st.ReplaceDiscovery(ctx, snapshot))
			items, err := st.GraphSummaries(ctx, "qa")
			check(err)
			got := items[svc.ID]
			if len(items) != 1 || !got.Pending || got.Interfaces != 3 || got.Operations != 2 || got.Calls != 8 || got.Errors != 2 ||
				!slices.Equal(got.Protocols, []domain.Protocol{domain.ProtocolGRPC, domain.ProtocolOpenAPI}) || !slices.Equal(got.ServiceAliases, []string{"catalog", "shop"}) {
				t.Fatalf("bad summary: %+v", items)
			}
			check(st.ReplaceDiscovery(ctx, store.DiscoverySnapshot{Origin: store.KubernetesOrigin}))
			all, err := st.GraphSummaries(ctx, "")
			check(err)
			if len(all) != 2 || !all[other.ID].Pending || !all[svc.ID].Pending || len(all[svc.ID].ServiceAliases) != 0 {
				t.Fatalf("unexpected combined summary: %+v", all)
			}
			check(st.DeleteService(ctx, other.ID))
			remaining, err := st.GraphSummaries(ctx, "")
			check(err)
			if len(remaining) != 1 || !remaining[svc.ID].Pending {
				t.Fatal(remaining)
			}
		})
	}
}
