package api_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

type auditUnavailable struct{ store.Store }

func (a auditUnavailable) WithServiceTx(ctx context.Context, id string, fn func(store.Store) error) error {
	return a.Store.WithServiceTx(ctx, id, func(tx store.Store) error { return fn(auditUnavailable{tx}) })
}

func (auditUnavailable) AppendAuditEvent(context.Context, *domain.AuditEvent) error {
	return errors.New("audit unavailable")
}

func TestDeclarationWritesAndAuditCommitTogether(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if dsn := os.Getenv("TESSERA_TEST_POSTGRES"); dsn != "" {
		databases["postgres"] = dsn
	}
	for name, dsn := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			start := func(db store.Store) *httptest.Server {
				return httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, db, nil, nil, nil, nil, nil, nil))
			}
			live, broken := start(st), start(auditUnavailable{st})
			defer live.Close()
			defer broken.Close()
			request := func(server *httptest.Server, method, path string, body any, want int) map[string]any {
				t.Helper()
				res, out := doJSON(t, method, server.URL+"/api/v1/"+path, body)
				if res.StatusCode != want {
					t.Fatalf("%s %s: got %d want %d: %+v", method, path, res.StatusCode, want, out)
				}
				return out
			}
			caller, producer := &domain.Service{Name: uuid.NewString()}, &domain.Service{Name: uuid.NewString()}
			for _, svc := range []*domain.Service{caller, producer} {
				if err := st.CreateService(ctx, svc); err != nil {
					t.Fatal(err)
				}
			}
			const promote = "discover/promote-edge"
			body := map[string]any{"consumer_service_id": caller.ID, "producer_service_id": producer.ID, "operation_key": "Query.item", "used_fields": []string{" price "}}
			request(broken, http.MethodPost, promote, body, 500)
			created := request(live, http.MethodPost, promote, body, 201)
			id := created["id"].(string)
			path := "dependencies/" + id
			remove := func(dep map[string]any) string {
				return path + "?expected_updated_at=" + url.QueryEscape(dep["updated_at"].(string))
			}
			body["used_fields"] = []string{"id"}
			if out := request(live, http.MethodPost, promote, body, 409); out["code"] != "DECLARATION_STALE" {
				t.Fatal(out)
			}
			body["expected_updated_at"] = created["updated_at"]
			request(broken, http.MethodPost, "dependencies", body, 500)
			edited := request(live, http.MethodPost, "dependencies", body, 201)
			request(live, http.MethodDelete, path+"?expected_updated_at=", nil, 400)
			request(live, http.MethodDelete, path+"?expected_updated_at=invalid", nil, 400)
			if out := request(live, http.MethodDelete, remove(created), nil, 409); out["code"] != "DECLARATION_STALE" {
				t.Fatal(out)
			}
			request(broken, http.MethodDelete, remove(edited), nil, 500)
			if latest, err := st.GetDependency(ctx, id); err != nil || len(latest.UsedFields) != 1 || latest.UsedFields[0] != "id" {
				t.Fatalf("delete lost a concurrent edit: %+v %v", latest, err)
			}
			request(live, http.MethodDelete, remove(edited), nil, 204)
			request(live, http.MethodDelete, path, nil, 404)
			events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id})
			if err != nil || len(events) != 3 {
				t.Fatalf("audit events: %+v %v", events, err)
			}
			want := map[string]string{"dependency.promoted": "price", "dependency.declared": "id", "dependency.deleted": "id"}
			for _, e := range events {
				if e.EntityType != "dependency" || e.Payload["used_fields"].([]any)[0] != want[e.Action] || e.Payload["producer_service_id"] != producer.ID {
					t.Fatal(e)
				}
				delete(want, e.Action)
			}
			if len(want) != 0 {
				t.Fatal(want)
			}
		})
	}
}
