package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestKubernetesSnapshotScopeAndPermissions(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // A receiver has no reason to invoke kubectl.
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := NewServer(config.Config{}, st, nil, nil, nil, nil, nil, nil)
	if err := st.CreateTeam(ctx, &domain.Team{ID: "shop", Name: "shop"}); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"write", "admin"} {
		if err := st.CreateAPIKey(ctx, &domain.APIKey{KeyHash: sha256Hex(scope), TeamID: "shop", Scopes: []string{scope}}); err != nil {
			t.Fatal(err)
		}
	}
	post := func(key, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/discover/k8s/snapshot", strings.NewReader(body))
		req.Header.Set("X-API-Key", key)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != want || strings.Contains(rec.Body.String(), "private-marker") {
			t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
		}
		if want == http.StatusOK && !strings.Contains(rec.Body.String(), `"imported":true`) {
			t.Fatalf("no import: %s", rec.Body.String())
		}
	}
	const snapshot = `{"namespace":"blue","nodes":[
 {"name":"orders","resource_name":"orders","kind":"service","workload_kind":"Deployment","service_names":[]},
 {"name":"orders-next","resource_name":"orders-next","kind":"service","workload_kind":"Deployment","service_names":["orders"]}
 ],"edges":[]}`
	const empty = `{"namespace":"blue","nodes":[],"edges":[]}`
	post("", snapshot, http.StatusUnauthorized)
	post("write", snapshot, http.StatusForbidden)
	post("admin", snapshot, http.StatusOK)
	post("admin", strings.Replace(snapshot, "blue", "green", 1), http.StatusOK)
	resource := domain.KubernetesResource{Namespace: "blue", Kind: "Service", Name: "orders"}
	expected, err := st.GetServiceByName(ctx, "orders-next", "production")
	if err != nil {
		t.Fatal(err)
	}
	before, err := st.GetKubernetesBinding(ctx, resource)
	if err != nil || before.ID != expected.ID {
		t.Fatalf("wrong selector binding: %+v %v", before, err)
	}
	for _, body := range []string{
		`{}`, `{"namespace":"blue","nodes":[]}`, empty + "{}",
		strings.Replace(empty, `"nodes"`, `"private-marker":"test","nodes"`, 1),
		strings.Replace(snapshot, `"orders-next","resource_name"`, `"orders","resource_name"`, 1),
		strings.Replace(empty, `"edges":[]`, `"edges":[{"consumer":"orders","producer":"unknown"}]`, 1),
	} {
		post("admin", body, http.StatusBadRequest)
	}
	post("write", empty, http.StatusForbidden)
	same, err := st.GetKubernetesBinding(ctx, resource)
	if err != nil || same.ID != before.ID {
		t.Fatalf("invalid snapshot changed existing binding: %+v %v", same, err)
	}
	post("admin", empty, http.StatusOK)
	if _, err := st.GetKubernetesBinding(ctx, resource); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("stale blue binding: %v", err)
	}
	resource.Namespace = "green"
	if _, err := st.GetKubernetesBinding(ctx, resource); err != nil {
		t.Fatalf("cleared a different namespace: %v", err)
	}
}
