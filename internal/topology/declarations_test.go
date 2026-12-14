package topology_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

func TestDeclarationCoverageAgreesWithGraphAndDrift(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	must(err)
	defer st.Close()
	web, shop, other := &domain.Service{Name: "web"}, &domain.Service{Name: "shop"}, &domain.Service{Name: "other"}
	for _, svc := range []*domain.Service{web, shop, other} {
		must(st.CreateService(ctx, svc))
	}
	publish := func(name string, keys ...string) string {
		iface := &domain.ServiceInterface{ServiceID: shop.ID, Name: name, Protocol: domain.ProtocolOpenAPI}
		must(st.CreateInterface(ctx, iface))
		c := &domain.Contract{InterfaceID: iface.ID, ServiceID: shop.ID, Protocol: iface.Protocol, Version: "1.0.0"}
		for _, key := range keys {
			c.Operations = append(c.Operations, domain.Operation{Key: key})
		}
		must(st.CreateContract(ctx, c))
		iface.ActiveContractID = c.ID
		must(st.UpdateInterface(ctx, iface))
		return iface.ID
	}
	const shared = "GET /items/{id}"
	const unique = "GET /search"
	public := publish("public", shared, unique, "GET /items/export")
	private := publish("private", shared)
	add := func(from, iface, key string, source domain.DependencySource, calls int64) string {
		d := &domain.ServiceDependency{ConsumerServiceID: from, ProducerServiceID: shop.ID, InterfaceID: iface, OperationKey: key, Source: source, CallCount: calls}
		must(st.UpsertDependency(ctx, d))
		return d.ID
	}
	first := add(web.ID, public, shared, domain.SourceDeclared, 0)
	second := add(web.ID, public, unique, domain.SourceDeclared, 0)
	observed := add(web.ID, public, "GET /items/42", domain.SourceOTLP, 1)
	internal := add(web.ID, private, "GET /items/42", domain.SourceOTLP, 2)
	unknown := add(web.ID, "", "GET /items/42", domain.SourceOTLP, 3)
	search := add(web.ID, "", unique, domain.SourceOTLP, 4)
	literal := add(web.ID, public, "GET /items/export", domain.SourceOTLP, 5)
	outsider := add(other.ID, public, "GET /items/42", domain.SourceOTLP, 6)
	shadow := add(web.ID, private, "GET /other", domain.SourceOTLP, 7)
	unknownCall := add(web.ID, "", "*", domain.SourceOTLP, 8)
	rows, err := st.ListAllDependencies(ctx)
	must(err)
	must(topology.AnnotateDeclarations(ctx, st, rows))
	for _, d := range rows {
		want := map[string]string{observed: first, search: second}[d.ID]
		key := map[string]string{observed: shared, internal: shared, unknown: shared, search: unique, literal: "GET /items/export", outsider: shared}[d.ID]
		if d.ContractOperationKey != key {
			t.Errorf("contract key for %+v want %q", d, key)
		}
		if d.DeclarationID != want || (d.PromotionIssue != "") != (d.ID == shadow || d.ID == unknownCall) {
			t.Errorf("coverage for %+v want %q", d, want)
		}
	}
	graph, err := topology.NewGraphBuilder(st).BuildServiceGraph(ctx, "", "")
	must(err)
	var missing []int64
	for _, edge := range graph.Edges {
		if !edge.Undeclared {
			t.Fatal(edge)
		}
		for _, op := range edge.Operations {
			if op.Undeclared {
				missing = append(missing, op.CallCount)
			}
		}
	}
	slices.Sort(missing)
	if !slices.Equal(missing, []int64{2, 3, 5, 6, 7, 8}) {
		t.Fatalf("wrong undeclared operations: %v", missing)
	}
	drift := topology.NewDriftAnalyzer(st, time.Hour)
	for _, filter := range []string{"", shop.ID} {
		report, err := drift.Analyze(ctx, filter)
		must(err)
		want := map[int64]string{2: private, 3: "", 5: public, 6: public, 7: private, 8: ""}
		for _, f := range report.Findings {
			iface, ok := want[f.ObservedCalls]
			if !ok || f.Kind != domain.DriftUndeclaredConsumer || iface != f.InterfaceID || (f.PromotionIssue != "") != (f.ObservedCalls >= 7) {
				t.Fatalf("wrong scope: %+v", f)
			}
			if f.ObservedCalls == 2 && (f.InterfaceName != "private" || f.OperationKey != shared ||
				f.Message != "web called GET /items/{id} on shop 2 times without a declaration") {
				t.Fatal(f)
			}
			delete(want, f.ObservedCalls)
		}
		if len(want) != 0 {
			t.Fatalf("missing findings %v", want)
		}
	}
	wildcard := add(web.ID, private, "*", domain.SourceDeclared, 0)
	all := add(web.ID, "", shared, domain.SourceDeclared, 0)
	rows, err = st.ListAllDependencies(ctx)
	must(err)
	must(topology.AnnotateDeclarations(ctx, st, rows))
	for _, d := range rows {
		want := map[string]string{observed: first, search: second, internal: all, unknown: all, literal: "", outsider: "", shadow: wildcard}[d.ID]
		if d.DeclarationID != want {
			t.Errorf("updated coverage for %+v want %q", d, want)
		}
	}
}

func TestDeclarationsBeforePublicationAndUnknownOperations(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, name := range []string{"shop", "web"} {
		if err := st.CreateService(ctx, &domain.Service{ID: name, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []domain.ServiceDependency{
		{Source: domain.SourceDeclared, OperationKey: "GET /items/{id}"},
		{Source: domain.SourceDeclared, OperationKey: "GET /updates"},
		{Source: domain.SourceOTLP, OperationKey: "GET /items/3", CallCount: 5},
		{Source: domain.SourceOTLP, OperationKey: "*", CallCount: 2},
	} {
		d.ProducerServiceID, d.ConsumerServiceID = "shop", "web"
		d.FirstSeenAt = time.Now().Add(-time.Hour)
		if err := st.UpsertDependency(ctx, &d); err != nil {
			t.Fatal(err)
		}
	}
	report, err := topology.NewDriftAnalyzer(st, time.Minute).Analyze(ctx, "shop")
	if err != nil || len(report.Findings) != 1 || report.Findings[0].OperationKey != "*" || report.Findings[0].PromotionIssue == "" {
		t.Fatalf("unknown traffic was used to infer stale dependencies or a declaration: %+v %v", report, err)
	}
}

type countingRoutes struct {
	store.Store
	requested []string
}

func (s *countingRoutes) ActiveContractSummaries(ctx context.Context, ids []string) (map[string][]store.ActiveContractSummary, error) {
	s.requested = append(s.requested, ids...)
	return s.Store.ActiveContractSummaries(ctx, ids)
}

func TestGraphOnlyResolvesRoutesWhereCoverageCanDependOnThem(t *testing.T) {
	ctx := t.Context()
	db, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := &countingRoutes{Store: db}
	for _, name := range []string{"web", "untracked", "wildcard", "graphql", "template"} {
		if err := st.CreateService(ctx, &domain.Service{ID: name, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ service, observed, declared string }{
		{"untracked", "GET /1", ""}, {"wildcard", "GET /2", "*"},
		{"graphql", "Query.items", "Query.items"}, {"template", "GET /3", "GET /{id}"},
	} {
		add := func(source domain.DependencySource, key string, count int64) {
			t.Helper()
			err := st.UpsertDependency(ctx, &domain.ServiceDependency{
				ConsumerServiceID: "web", ProducerServiceID: tc.service, Source: source, OperationKey: key, CallCount: count,
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		add(domain.SourceOTLP, tc.observed, 1)
		if tc.declared != "" {
			add(domain.SourceDeclared, tc.declared, 0)
		}
	}
	g, err := topology.NewGraphBuilder(st).BuildServiceGraph(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.requested, []string{"template"}) || len(g.Edges) != 4 {
		t.Fatalf("requested %v, edges %v", st.requested, g.Edges)
	}
	report, err := topology.NewDriftAnalyzer(st, time.Hour).Analyze(ctx, "untracked")
	if err != nil || len(report.Findings) != 1 || report.Findings[0].Message != "web called GET /1 on untracked once without a declaration" {
		t.Fatalf("single call drift: %+v, %v", report, err)
	}
	for _, edge := range g.Edges {
		if edge.Undeclared != (edge.ProducerID == "untracked") {
			t.Error(edge)
		}
	}
}
