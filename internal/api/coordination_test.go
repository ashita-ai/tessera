package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestAuthenticatedReview(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := engine.NewRegistry(graphqlengine.New())
	c := coordinator.New(st, reg, nil, false)
	srv := NewServer(config.Config{}, st, reg, c, nil, mcp.NewServer(st, c, time.Hour), nil, nil)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"consumer", "producer"} {
		must(st.CreateTeam(ctx, &domain.Team{ID: name, Name: name, SlackWebhookURL: "https://example.org/hidden"}))
		must(st.CreateService(ctx, &domain.Service{ID: name, Name: name, OwnerTeamID: name}))
		must(st.CreateAPIKey(ctx, &domain.APIKey{TeamID: name, KeyHash: sha256Hex(name), Scopes: []string{"write"}}))
	}
	must(st.CreateAPIKey(ctx, &domain.APIKey{TeamID: "producer", KeyHash: sha256Hex("admin"), Scopes: []string{"admin"}}))
	must(st.CreateWebhook(ctx, &domain.WebhookConfig{URL: "https://example.org/hidden?token=hidden", Secret: "hidden"}))
	must(st.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: "producer", ConsumerServiceID: "consumer", OperationKey: "Query.order", UsedFields: []string{"id"}}))
	request := func(key, path, body string, status int) string {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-API-Key", key)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != status || strings.Contains(rec.Body.String(), "hidden") {
			t.Fatalf("%s returned %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	request("", "/mcp", "{}", 401)
	request("consumer", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, 200)
	request("consumer", "/api/v1/api-keys", "{}", 403)
	request("consumer", "/api/v1/teams", "", 200)
	request("consumer", "/api/v1/webhooks", "", 200)
	const path = "/api/v1/services/producer/publish"
	input := func(fields string) string {
		return `{"interfaces":[{"interface_name":"api","protocol":"graphql","raw_spec":"type Query { ` + fields + ` }"}]}`
	}
	request("producer", path+"?environment=staging", input("id: ID"), 404)
	request("producer", path+"?environment=production", input("order: String id: ID"), 201)
	must(st.CreateService(ctx, &domain.Service{ID: "producer-staging", Name: "producer", Environment: "staging", OwnerTeamID: "producer"}))
	if got := request("producer", "/api/v1/services/producer?environment=staging", "", 200); !strings.Contains(got, "producer-staging") {
		t.Fatalf("incorrect service environment %s", got)
	}
	request("producer", path, `{"force":true,"force_reason":"urgent"}`, 403)
	request("producer", path, input("id: ID")+"{}", 400)
	var result coordinator.PublishResult
	must(json.Unmarshal([]byte(request("producer", path, input("id: ID"), 202)), &result))
	for _, participant := range []string{"producer", "consumer", "producer-staging", "consum"} {
		got := request("consumer", "/api/v1/changesets?status=pending&participant_id="+participant+"&q=query.order", "", 200)
		want := participant == "producer" || participant == "consumer"
		if strings.Contains(got, result.ChangeSet.ID) != want {
			t.Fatalf("unexpected review list for participant %s: %s", participant, got)
		}
	}
	if got := request("consumer", "/api/v1/changesets?status=pending&q=query.order", "", 200); !strings.Contains(got, result.ChangeSet.ID) {
		t.Fatalf("matched operation missing: %s", got)
	}
	if got := request("consumer", "/api/v1/changesets?status=pending&q=unrelated", "", 200); strings.Contains(got, result.ChangeSet.ID) {
		t.Fatalf("unmatched review: %s", got)
	}
	detail := "/api/v1/changesets/" + result.ChangeSet.ID
	const approve = `{"consumer_service_id":"consumer","response":"approved"}`
	request("consumer", detail+"/withdraw", "{}", 403)
	request("consumer", detail+"/refresh", "{}", 403)
	request("consumer", detail+"/rebase/preview", "{}", 403)
	request("consumer", detail+"/rebase", "{}", 403)
	request("producer", detail+"/rebase/preview", "{}", 409)
	request("producer", detail+"/rebase", "{}", 400)
	request("admin", detail+"/rebase/preview", "{", 400)
	request("producer", detail+"/refresh", "{", 400)
	if got := request("producer", detail+"/refresh", "{}", 409); !strings.Contains(got, "CHANGESET_CURRENT") {
		t.Fatal(got)
	}
	must(st.CreateService(ctx, &domain.Service{ID: "late", Name: "late", OwnerTeamID: "consumer"}))
	must(st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: "late", ProducerServiceID: "producer", OperationKey: "Query.order"}))
	if got := request("producer", detail, "", 200); !strings.Contains(got, "CHANGESET_IMPACT_CHANGED") || !strings.Contains(got, `"kind":"added"`) || !strings.Contains(got, `"name":"late"`) {
		t.Fatal(got)
	}
	rpc := request("consumer", "/mcp", `{"jsonrpc":"2.0","method":"tools/call","id":1,"params":{"name":"tessera_get_changeset","arguments":{"changeset_id":"`+result.ChangeSet.ID+`"}}}`, 200)
	if !strings.Contains(rpc, "CHANGESET_IMPACT_CHANGED") || !strings.Contains(rpc, "migration_steps") || !strings.Contains(rpc, "late") {
		t.Fatalf("incomplete MCP review: %s", rpc)
	}
	var refreshed struct {
		ChangeSet domain.ChangeSet `json:"changeset"`
	}
	must(json.Unmarshal([]byte(request("producer", detail+"/refresh", `{"actor":"owner"}`, 201)), &refreshed))
	if refreshed.ChangeSet.ID == "" || refreshed.ChangeSet.ID == result.ChangeSet.ID || len(refreshed.ChangeSet.AffectedServices) != 2 {
		t.Fatalf("missing updated review: %+v", refreshed)
	}
	request("admin", detail+"/refresh", "{}", 409)
	detail = "/api/v1/changesets/" + refreshed.ChangeSet.ID
	request("producer", detail+"/acknowledge", approve, 403)
	request("consumer", detail+"/force-publish", `{"reason":"urgent"}`, 403)
	request("consumer", detail+"/acknowledge", `{"consumer_service_id":"consumer","response":"migrating","expected_acknowledgment_id":""}`, 400)
	var saved coordinator.ResponseResult
	must(json.Unmarshal([]byte(request("consumer", detail+"/acknowledge", `{"consumer_service_id":"consumer","response":"migrating","expected_acknowledgment_id":"none"}`, 200)), &saved))
	var after coordinator.Review
	must(json.Unmarshal([]byte(request("consumer", detail, "", 200)), &after))
	if saved.AcknowledgmentID == "" || len(after.Acknowledgments) != 1 || after.Acknowledgments[0].ID != saved.AcknowledgmentID {
		t.Fatalf("response ID does not match saved decision: %q %+v", saved.AcknowledgmentID, after.Acknowledgments)
	}
	if got := request("consumer", detail+"/acknowledge", `{"consumer_service_id":"consumer","response":"approved","expected_acknowledgment_id":"none"}`, 409); !strings.Contains(got, "ACKNOWLEDGMENT_STALE") {
		t.Fatalf("wrong conflict: %s", got)
	}
	request("producer", path, input("order: String id: ID price: Int"), 201)
	for _, response := range []string{
		request("producer", detail, "", 200),
		request("admin", detail+"/refresh", "{}", 409),
		request("consumer", detail+"/acknowledge", approve, 409),
		request("admin", detail+"/force-publish", `{"reason":"urgent"}`, 409),
	} {
		if !strings.Contains(response, "CHANGESET_STALE") {
			t.Fatalf("missing conflict: %s", response)
		}
	}
	request("producer", detail+"/withdraw", "{}", 200)
	var stats struct {
		Contracts int `json:"contracts"`
		Active    int `json:"active_contracts"`
		Pending   int `json:"pending_changesets"`
	}
	must(json.Unmarshal([]byte(request("producer", "/api/v1/stats", "", 200)), &stats))
	if stats.Contracts != 2 || stats.Active != 1 || stats.Pending != 0 {
		t.Fatalf("wrong stats: %#v", stats)
	}
}
