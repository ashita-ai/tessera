package sqlstore

import (
	"errors"
	"os"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func TestKubernetesBindingSnapshots(t *testing.T) {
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
			blue := &domain.Service{Name: "api.blue"}
			green := &domain.Service{Name: "api.green"}
			for _, svc := range []*domain.Service{blue, green} {
				if err := st.CreateService(ctx, svc); err != nil {
					t.Fatal(err)
				}
			}
			b := domain.KubernetesResource{Namespace: "blue", Kind: "Service", Name: "api"}
			g := domain.KubernetesResource{Namespace: "green", Kind: "Service", Name: "api"}
			workload := domain.KubernetesResource{Namespace: "blue", Kind: "Deployment", Name: "api"}
			check := func(key domain.KubernetesResource, want string) {
				t.Helper()
				got, err := st.GetKubernetesBinding(ctx, key)
				if want == "" && errors.Is(err, domain.ErrNotFound) {
					return
				}
				if err != nil || got.ID != want {
					t.Fatalf("%v got %v (%v), want %q", key, got, err, want)
				}
			}
			replace := func(namespace string, bindings map[domain.KubernetesResource]string) error {
				snapshot := store.DiscoverySnapshot{Origin: store.KubernetesOrigin, Bindings: bindings}
				if namespace != "" {
					snapshot.Namespaces = map[string]bool{namespace: true}
				}
				return st.ReplaceDiscovery(ctx, snapshot)
			}
			all := map[domain.KubernetesResource]string{b: blue.ID, g: green.ID, workload: blue.ID}
			if err := replace("", all); err != nil {
				t.Fatal(err)
			}
			if err := replace("blue", all); err == nil {
				t.Fatal("mixed namespaces accepted during scoped refresh")
			}
			check(b, blue.ID)
			check(g, green.ID)
			check(workload, blue.ID)
			if err := replace("blue", nil); err != nil {
				t.Fatal(err)
			}
			check(b, "")
			check(workload, "")
			check(g, green.ID)
			if err := st.DeleteService(ctx, green.ID); err != nil {
				t.Fatal(err)
			}
			check(g, "")
		})
	}
}

func TestRepositoryBindingsRespectDiscoveryScope(t *testing.T) {
	dbs := map[string]string{"sqlite": "sqlite://:memory:"}
	if url := os.Getenv("TESSERA_TEST_POSTGRES"); url != "" {
		dbs["postgres"] = testPostgresSchema(t, url)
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
			blue := &domain.Service{Name: "blue"}
			green := &domain.Service{Name: "green"}
			check(st.CreateService(ctx, blue))
			check(st.CreateService(ctx, green))
			key := domain.KubernetesResource{Kind: "Service", Namespace: "shop", Name: "public"}
			replace := func(origin, id string) {
				snapshot := store.DiscoverySnapshot{Origin: origin}
				if id != "" {
					snapshot.Bindings = map[domain.KubernetesResource]string{key: id}
				}
				check(st.ReplaceDiscovery(ctx, snapshot))
			}
			want := func(id string) {
				t.Helper()
				binding, err := st.GetKubernetesBinding(ctx, key)
				if id == "" {
					if !errors.Is(err, domain.ErrNotFound) {
						t.Fatalf("expected unresolved alias: %v %v", binding, err)
					}
				} else if err != nil || binding.ID != id {
					t.Fatalf("wanted %q, got %v %v", id, binding, err)
				}
				summaries, err := st.GraphSummaries(ctx, "")
				check(err)
				for _, svc := range []string{blue.ID, green.ID} {
					aliases := summaries[svc].ServiceAliases
					if svc == id && (len(aliases) != 1 || aliases[0] != key.Name) || svc != id && len(aliases) != 0 {
						t.Fatal(summaries)
					}
				}
			}
			replace("repo:one", blue.ID)
			replace("repo:two", blue.ID)
			want(blue.ID)
			replace("repo:one", green.ID)
			want("") // disagreement
			replace("repo:two", "")
			want(green.ID)
			if err := st.ReplaceDiscovery(ctx, store.DiscoverySnapshot{Origin: "repo:one", Bindings: map[domain.KubernetesResource]string{key: ""}}); err == nil {
				t.Fatal("invalid update accepted")
			}
			want(green.ID)
			cluster := store.DiscoverySnapshot{Origin: store.KubernetesOrigin, Namespaces: map[string]bool{"elsewhere": true}}
			check(st.ReplaceDiscovery(ctx, cluster))
			want(green.ID)
			cluster.Namespaces = map[string]bool{"shop": true}
			cluster.Bindings = map[domain.KubernetesResource]string{key: blue.ID}
			check(st.ReplaceDiscovery(ctx, cluster))
			want(blue.ID)
			cluster.Bindings = nil
			check(st.ReplaceDiscovery(ctx, cluster))
			replace("repo:one", green.ID)
			want("") // completed empty namespace remains authoritative
			key.Namespace = "new"
			replace("repo:one", green.ID)
			want(green.ID)
			replace(store.KubernetesOrigin, "")
			want("")
		})
	}
}
