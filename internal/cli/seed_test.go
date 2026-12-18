package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestOfflineDemo(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	coord := coordinator.New(st, newEngineRegistry(), nil, false)
	for range 2 {
		if err := SeedDemo(ctx, st, coord); err != nil {
			t.Fatal(err)
		}
	}
	repos, err := st.ListRepos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range repos {
		if repo.SyncEnabled {
			t.Fatal("demo repository polls the network")
		}
	}
	cs, err := st.ListChangeSets(ctx, store.ChangeSetFilter{Status: domain.ChangeSetPending})
	if err != nil || len(cs) != 1 || len(cs[0].AffectedServices) != 1 {
		t.Fatalf("missing sample proposal: %+v, %v", cs, err)
	}
	blocker := cs[0].AffectedServices[0]
	if blocker.ServiceName != "billing-svc" || !strings.Contains(blocker.Reason, "currency") {
		t.Fatalf("wrong consumer: %+v", blocker)
	}
	if blocker.ObservedCalls != 42100 || !slices.Equal(blocker.DependencySources, []string{"declared", "otlp"}) {
		t.Fatalf("expected a declaration corroborated by simulated traffic: %+v", blocker)
	}
	deps, err := st.ListDependencies(ctx, "", cs[0].ServiceID)
	if err != nil {
		t.Fatal(err)
	}
	var observed int64
	for _, d := range deps {
		if d.OperationKey != "GET /orders/{id}" {
			continue
		}
		if d.Source == domain.SourceOTLP {
			observed += d.CallCount
			if len(d.UsedFields) != 0 {
				t.Fatal("traffic cannot establish field use")
			}
		} else if d.CallCount != 0 {
			t.Fatalf("non-traffic row with calls %+v", d)
		}
	}
	if observed != 133600 {
		t.Fatalf("GET /orders/{id} traffic %d", observed)
	}
	resolved, contracts, err := coord.Acknowledge(ctx, cs[0].ID, blocker.ServiceID, domain.AckApproved, "demo", "migrated", nil)
	if err != nil || resolved.Status != domain.ChangeSetPublished || len(contracts) != 1 || contracts[0].Version != "2.0.0" {
		t.Fatalf("demo resolution failed: %+v %v", contracts, err)
	}
}

func TestSingleSpecSelectsUnambiguousBaseline(t *testing.T) {
	file := filepath.Join(t.TempDir(), "proposed.graphql")
	if err := os.WriteFile(file, []byte("type Query { id: ID }"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, names := range [][]string{{}, {"orders"}, {"orders", "public"}, {"orders", "proposed"}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/services/orders/interfaces" {
				t.Errorf("unexpected path: %s", r.URL.Path)
			}
			var interfaces []domain.ServiceInterface
			for _, name := range names {
				interfaces = append(interfaces, domain.ServiceInterface{Name: name, Protocol: domain.ProtocolGraphQL})
			}
			json.NewEncoder(w).Encode(map[string]any{"interfaces": interfaces})
		}))
		opts := submissionOptions{serviceRef: "orders", specFile: file, serverURL: srv.URL}
		_, subs, err := opts.loadSingleSpec(t.Context())
		srv.Close()
		if len(names) == 2 && names[1] == "public" {
			if err == nil || !strings.Contains(err.Error(), "--interface") {
				t.Fatalf("ambiguous choice accepted: %v", err)
			}
			continue
		}
		want := "proposed"
		if len(names) == 1 {
			want = names[0]
		}
		if err != nil || len(subs) != 1 || subs[0].InterfaceName != want || !subs[0].PreserveGuarantees {
			t.Fatalf("incorrect submission %+v %v", subs, err)
		}
	}
}

func TestDemoWireBreakOnlyAffectsGRPCCaller(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := coordinator.New(st, newEngineRegistry(), nil, false)
	if err := SeedDemo(ctx, st, c); err != nil {
		t.Fatal(err)
	}
	orders, err := st.GetServiceByName(ctx, "orders-api", "production")
	if err != nil {
		t.Fatal(err)
	}
	iface, err := st.GetInterfaceByName(ctx, orders.ID, "orders-grpc")
	if err != nil {
		t.Fatal(err)
	}
	active, err := st.GetActiveContract(ctx, iface.ID)
	if err != nil {
		t.Fatal(err)
	}
	input := coordinator.PublishInput{ServiceID: orders.ID, Interfaces: []coordinator.InterfaceSubmission{{
		InterfaceName: iface.Name, Protocol: iface.Protocol, RawSpec: strings.Replace(active.RawSpec, "int64 total_cents", "sint64 total_cents", 1),
	}}}
	res, err := c.Check(ctx, input)
	if err != nil || len(res.AffectedServices) != 1 || res.AffectedServices[0].ServiceName != "fulfillment-worker" {
		t.Fatalf("wrong wire impact: %v %+v", err, res)
	}
}
