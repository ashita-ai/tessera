package sqlstore

import (
	"os"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func TestStaticEvidenceLifetimes(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		databases["postgres"] = testPostgresSchema(t, raw)
	}
	for name, dsn := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			client, api := &domain.Service{Name: "client"}, &domain.Service{Name: "api"}
			for _, svc := range []*domain.Service{client, api} {
				if err := st.CreateService(ctx, svc); err != nil {
					t.Fatal(err)
				}
			}
			edge := domain.ServiceDependency{ConsumerServiceID: client.ID, ProducerServiceID: api.ID,
				OperationKey: "GET /orders", Source: domain.SourceStatic, Confidence: 0.85}
			for _, source := range []domain.DependencySource{domain.SourceOTLP, domain.SourceDeclared} {
				d := edge
				d.Source = source
				if source == domain.SourceOTLP {
					d.CallCount = 41
				} else {
					d.UsedFields = []string{"id"}
				}
				if err := st.UpsertDependency(ctx, &d); err != nil {
					t.Fatal(err)
				}
			}
			refresh := func(origin, site string) {
				t.Helper()
				snapshot := store.DiscoverySnapshot{Origin: origin}
				if site != "" {
					d := edge
					d.CallSite = site
					snapshot.Dependencies = []domain.ServiceDependency{d}
				}
				if err := st.ReplaceDiscovery(ctx, snapshot); err != nil {
					t.Fatal(err)
				}
			}
			originalID := ""
			check := func(site string) {
				t.Helper()
				deps, err := st.ListAllDependencies(ctx)
				if err != nil {
					t.Fatal(err)
				}
				bySource := map[domain.DependencySource]domain.ServiceDependency{}
				for _, d := range deps {
					bySource[d.Source] = d
				}
				declared := bySource[domain.SourceDeclared]
				if bySource[domain.SourceOTLP].CallCount != 41 || len(declared.UsedFields) != 1 || declared.UsedFields[0] != "id" {
					t.Fatalf("lost independent evidence: %+v", deps)
				}
				got, ok := bySource[domain.SourceStatic]
				if ok != (site != "") || got.CallSite != site {
					t.Fatalf("want static evidence %q got %+v", site, deps)
				}
				if ok && originalID != "" && got.ID != originalID {
					t.Fatal("recreated existing dependency")
				}
				originalID = got.ID
			}
			refresh("repo-a", "api/client.go:10")
			check("api/client.go:10")
			refresh("repo-b", "shop.js:9")
			check("shop.js:9")
			refresh("repo-b", "")
			check("api/client.go:10")
			bad := edge
			bad.Source = domain.SourceDeclared
			if err := st.ReplaceDiscovery(ctx, store.DiscoverySnapshot{Origin: "repo-a", Dependencies: []domain.ServiceDependency{bad}}); err == nil {
				t.Fatal("invalid snapshot accepted")
			}
			check("api/client.go:10")
			refresh("repo-a", "")
			check("")
		})
	}
}

func TestEndpointsAndOutboundCallsPersistenceAndCleanup(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		databases["postgres"] = testPostgresSchema(t, raw)
	}
	for name, dsn := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			producer := &domain.Service{Name: "orders"}
			consumer := &domain.Service{Name: "checkout"}
			for _, svc := range []*domain.Service{producer, consumer} {
				if err := st.CreateService(ctx, svc); err != nil {
					t.Fatal(err)
				}
			}

			if err := st.ReplaceDiscovery(ctx, store.DiscoverySnapshot{
				Origin: "repo:orders",
				Endpoints: []domain.ServiceEndpoint{
					{ServiceID: producer.ID, Host: "api.orders.example", BasePath: "/v1", Source: "openapi"},
				},
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.ReplaceDiscovery(ctx, store.DiscoverySnapshot{
				Origin: "repo:checkout",
				OutboundCalls: []domain.OutboundCall{
					{ConsumerServiceID: consumer.ID, Protocol: "http", OperationKey: "GET /v1/orders/{}", TargetHost: "api.orders.example", CallSite: "client.ts:1"},
				},
			}); err != nil {
				t.Fatal(err)
			}

			// Namespace-scoped Kubernetes refresh must not wipe unrelated rows.
			if err := st.ReplaceDiscovery(ctx, store.DiscoverySnapshot{
				Origin:     store.KubernetesOrigin,
				Namespaces: map[string]bool{"shop": true},
			}); err != nil {
				t.Fatal(err)
			}

			eps, err := st.ListServiceEndpoints(ctx)
			if err != nil || len(eps) != 1 || eps[0].Host != "api.orders.example" || eps[0].BasePath != "/v1" {
				t.Fatalf("unexpected endpoints: %+v, err=%v", eps, err)
			}
			calls, err := st.ListOutboundCalls(ctx)
			if err != nil || len(calls) != 1 || calls[0].OperationKey != "GET /v1/orders/{}" {
				t.Fatalf("unexpected outbound calls: %+v, err=%v", calls, err)
			}

			// DeleteService cleans up endpoints and outbound calls.
			if err := st.DeleteService(ctx, producer.ID); err != nil {
				t.Fatal(err)
			}
			if err := st.DeleteService(ctx, consumer.ID); err != nil {
				t.Fatal(err)
			}
			eps, err = st.ListServiceEndpoints(ctx)
			if err != nil || len(eps) != 0 {
				t.Fatalf("expected 0 endpoints after delete, got %+v, err=%v", eps, err)
			}
			calls, err = st.ListOutboundCalls(ctx)
			if err != nil || len(calls) != 0 {
				t.Fatalf("expected 0 outbound calls after delete, got %+v, err=%v", calls, err)
			}
		})
	}
}
