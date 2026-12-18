package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

type summaryQueries struct {
	executor
	batches []int
}

func (q *summaryQueries) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.batches = append(q.batches, len(args))
	return q.executor.QueryContext(ctx, query, args...)
}

func TestActiveContractSummaries(t *testing.T) {
	dbs := map[string]string{"sqlite": "sqlite://:memory:"}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		dbs["postgres"] = testPostgresSchema(t, raw)
	}
	for name, dsn := range dbs {
		t.Run(name, func(t *testing.T) {
			st, err := Open(t.Context(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			testActiveContractSummaries(t, st)
		})
	}
}

func testActiveContractSummaries(t *testing.T, st *SQLStore) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	svc := &domain.Service{Name: "catalog"}
	other := &domain.Service{Name: "pricing"}
	removed := &domain.Service{Name: "removed"}
	for _, s := range []*domain.Service{svc, other, removed} {
		check(st.CreateService(ctx, s))
	}
	publish := func(serviceID, name string, protocol domain.Protocol, ops []domain.Operation, g *domain.ServiceGuarantees) (domain.ServiceInterface, domain.Contract) {
		t.Helper()
		iface := domain.ServiceInterface{ServiceID: serviceID, Name: name, Protocol: protocol}
		check(st.CreateInterface(ctx, &iface))
		c := domain.Contract{ServiceID: serviceID, InterfaceID: iface.ID, Protocol: protocol, Version: "1.0.0", Operations: ops, Guarantees: g}
		check(st.CreateContract(ctx, &c))
		iface.ActiveContractID = c.ID
		check(st.UpdateInterface(ctx, &iface))
		return iface, c
	}
	latency := 57.5
	g := &domain.ServiceGuarantees{LatencyP99Ms: &latency, AuthScheme: "oauth2"}
	http, web := publish(svc.ID, "web", domain.ProtocolOpenAPI, []domain.Operation{
		{Key: "POST /items", ResponseFields: []string{"id", "price"}}, {Key: "GET /items/{id}"},
	}, g)
	// A newer active row must not supersede the interface's actual pointer.
	check(st.CreateContract(ctx, &domain.Contract{
		ServiceID: svc.ID, InterfaceID: http.ID, Protocol: http.Protocol, Version: "2.0.0",
		Operations: []domain.Operation{{Key: "GET /unused"}},
	}))
	_, rpc := publish(svc.ID, "rpc", domain.ProtocolGRPC, nil, nil)
	_, err := st.db.ExecContext(ctx, st.rebind("UPDATE contracts SET operations = 'null' WHERE id = ?"), rpc.ID)
	check(err)
	_, gql := publish(other.ID, "public", domain.ProtocolGraphQL, nil, nil)
	check(st.CreateInterface(ctx, &domain.ServiceInterface{ServiceID: svc.ID, Name: "draft", Protocol: http.Protocol}))
	deleted, _ := publish(svc.ID, "deleted", http.Protocol, nil, nil)
	_, err = st.db.ExecContext(ctx, st.rebind("UPDATE service_interfaces SET deleted_at = ? WHERE id = ?"), formatTime(deleted.UpdatedAt), deleted.ID)
	check(err)
	publish(removed.ID, "deleted-service", http.Protocol, nil, nil)
	check(st.DeleteService(ctx, removed.ID))

	tracked := *st
	q := &summaryQueries{executor: st.db}
	tracked.db = q
	empty, err := tracked.ActiveContractSummaries(ctx, nil)
	check(err)
	if empty == nil || len(empty) != 0 || len(q.batches) != 0 {
		t.Fatalf("empty request: %#v, queries %v", empty, q.batches)
	}
	ids := []string{svc.ID}
	for i := range contractSummaryBatchSize {
		ids = append(ids, fmt.Sprintf("missing-%d", i))
	}
	ids = append(ids, svc.ID, other.ID, other.ID, removed.ID)
	got, err := tracked.ActiveContractSummaries(ctx, ids)
	check(err)
	want := map[string][]store.ActiveContractSummary{
		svc.ID: {
			{ServiceID: svc.ID, InterfaceID: rpc.InterfaceID, ContractID: rpc.ID, Protocol: rpc.Protocol, PublishedAt: rpc.PublishedAt, OperationKeys: []string{}},
			{ServiceID: svc.ID, InterfaceID: web.InterfaceID, ContractID: web.ID, Protocol: web.Protocol, PublishedAt: web.PublishedAt, Guarantees: g, OperationKeys: []string{"POST /items", "GET /items/{id}"}},
		},
		other.ID: {
			{ServiceID: other.ID, InterfaceID: gql.InterfaceID, ContractID: gql.ID, Protocol: gql.Protocol, PublishedAt: gql.PublishedAt, OperationKeys: []string{}},
		},
	}
	if !reflect.DeepEqual(got, want) || !slices.Equal(q.batches, []int{contractSummaryBatchSize, 3}) {
		t.Fatalf("summaries %v, want %v, batches %v", got, want, q.batches)
	}
	missing, err := st.ActiveContractSummaries(ctx, []string{"", "unknown", "x\x00", "\xff", "x') OR TRUE --", removed.ID})
	check(err)
	if missing == nil || len(missing) != 0 {
		t.Fatalf("unexpected summaries for missing services: %v", missing)
	}
	check(st.WithSnapshot(ctx, func(tx store.Store) error {
		got, err := tx.ActiveContractSummaries(ctx, []string{svc.ID})
		check(err)
		if len(got) != 1 || !reflect.DeepEqual(got[svc.ID], want[svc.ID]) {
			t.Fatalf("snapshot: %v", got)
		}
		return nil
	}))
	check(st.WithServiceTx(ctx, svc.ID, func(tx store.Store) error {
		http.ActiveContractID = ""
		check(tx.UpdateInterface(ctx, &http))
		got, err := tx.ActiveContractSummaries(ctx, []string{svc.ID})
		check(err)
		if !reflect.DeepEqual(got[svc.ID], want[svc.ID][:1]) {
			t.Fatalf("uncommitted pointer change not visible: %v", got)
		}
		return nil
	}))
}
