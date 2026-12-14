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
