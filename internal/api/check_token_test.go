package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestAPIConditionalPublication(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := engine.NewRegistry(graphqlengine.New())
	c := coordinator.New(st, reg, nil, false)
	srv := NewServer(config.Config{AuthDisabled: true}, st, reg, c, nil, nil, nil, nil)
	if err := st.CreateService(ctx, &domain.Service{ID: "producer", Name: "producer"}); err != nil {
		t.Fatal(err)
	}

	request := func(operation, body string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/services/producer/"+operation, strings.NewReader(body))
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s status %d, want %d: %s", operation, w.Code, want, w.Body)
		}
		if want == http.StatusConflict {
			var problem struct{ Code, Error string }
			if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil || problem.Code != "CHECK_STALE" || !strings.Contains(problem.Error, "check") {
				t.Fatalf("expected actionable stale result: %s", w.Body)
			}
		}
		return w.Body.Bytes()
	}
	check := func(body string) string {
		t.Helper()
		var verdict struct {
			Token string `json:"check_token"`
		}
		if err := json.Unmarshal(request("check", body, 200), &verdict); err != nil || verdict.Token == "" {
			t.Fatalf("missing check token: %v", err)
		}
		return verdict.Token
	}
	checked := func(body, token string) string {
		return `{"check_token":"` + token + `",` + body[1:]
	}
	const create = `{"interfaces":[{"interface_name":"query","protocol":"graphql","raw_spec":"type Query { id: ID }","expected_contract_id":""}]}`
	token := check(create)
	var published coordinator.PublishResult
	if err := json.Unmarshal(request("publish", checked(create, token), 201), &published); err != nil || len(published.Contracts) != 1 {
		t.Fatalf("initial publish: %+v %v", published, err)
	}
	// Another editor expected the same interface to be empty.
	request("check", create, 409)
	request("publish", create, 409)

	draft := strings.Replace(create, `"expected_contract_id":""`, `"expected_contract_id":"`+published.Contracts[0].ID+`"`, 1)
	draft = strings.Replace(draft, "id: ID", "id: ID name: String", 1)
	_ = check(draft)
	// Existing clients omit both fields and continue to publish normally.
	unconditional := strings.Replace(create, `,"expected_contract_id":""`, "", 1)
	unconditional = strings.Replace(unconditional, "id: ID", "id: ID name: String code: Int", 1)
	request("publish", unconditional, 201)
	request("check", draft, 409)
	request("publish", draft, 409)

	// An explicit recheck can omit the editor baseline. The token still
	// protects the interval between reviewing the new diff and publishing.
	fresh := strings.Replace(unconditional, "code: Int", "code: Int email: String", 1)
	token = check(fresh)
	request("publish", checked(strings.Replace(fresh, "email", "address", 1), token), 409)
	request("publish", checked(fresh, token), 201)
	request("publish", checked(fresh, token), 409)
}
