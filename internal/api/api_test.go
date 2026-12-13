package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/notify"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

func setupTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	st, err := sqlstore.Open(context.Background(), "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.LoadFromEnv()
	cfg.AuthDisabled = true
	reg := engine.NewRegistry(openapi.New(), grpcengine.New(), graphqlengine.New())
	disp := notify.NewDispatcher(st, "", nil, true)
	coord := coordinator.New(st, reg, disp, false)
	otlpRx := topology.NewOTLPReceiver(st)
	mcpSrv := mcp.NewServer(st, coord, cfg.ZombieWindow)
	syncer := discovery.NewGitSyncer(st, coord, filepath.Join(t.TempDir(), "repo-cache"), nil)
	srv := api.NewServer(cfg, st, reg, coord, otlpRx, mcpSrv, syncer, nil)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts
}

func doJSON(t *testing.T, method, url string, body any) (*http.Response, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, url, &buf)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestEndToEndRESTAndOTLPAndMCP(t *testing.T) {
	ts := setupTestServer(t)

	// 1. Health
	resp, body := doJSON(t, http.MethodGet, ts.URL+"/healthz", nil)
	if resp.StatusCode != 200 || body["dialect"] != "sqlite" {
		t.Fatalf("health unexpected: %d %+v", resp.StatusCode, body)
	}

	// 2. Create Team & 2 Services
	resp, team := doJSON(t, http.MethodPost, ts.URL+"/api/v1/teams", map[string]any{
		"name": "Core Services", "slack_channel": "#core",
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create team: %d %+v", resp.StatusCode, team)
	}
	teamID := team["id"].(string)

	_, orders := doJSON(t, http.MethodPost, ts.URL+"/api/v1/services", map[string]any{
		"name": "orders-api", "owner_team_id": teamID, "tier": "critical",
	})
	ordersID := orders["id"].(string)

	// 3. Publish gRPC v1 contract
	protoV1 := `syntax = "proto3"; package orders.v1; message GetReq { string id = 1; } message GetResp { string id = 1; int64 total = 2; } service Orders { rpc Get(GetReq) returns (GetResp); }`
	resp, pub := doJSON(t, http.MethodPost, ts.URL+"/api/v1/services/"+ordersID+"/publish", map[string]any{
		"actor": "evan",
		"interfaces": []map[string]any{{
			"interface_name": "orders-grpc",
			"protocol":       "grpc",
			"raw_spec":       protoV1,
		}},
	})
	if resp.StatusCode != 201 || pub["action"] != "published" {
		t.Fatalf("publish v1: %d %+v", resp.StatusCode, pub)
	}

	// 4. Ingest OTLP/HTTP JSON trace showing checkout-svc calling orders.v1.Orders/Get!
	otlpPayload := map[string]any{
		"resourceSpans": []map[string]any{
			{
				"resource": map[string]any{"attributes": []map[string]any{{"key": "service.name", "value": map[string]any{"stringValue": "checkout-svc"}}}},
				"scopeSpans": []map[string]any{{"spans": []map[string]any{{
					"spanId": "0101010101010101", "kind": 3, "name": "orders.v1.Orders/Get",
					"startTimeUnixNano": "1700000000000000000", "endTimeUnixNano": "1700000000015000000",
					"attributes": []map[string]any{
						{"key": "rpc.service", "value": map[string]any{"stringValue": "orders.v1.Orders"}},
						{"key": "rpc.method", "value": map[string]any{"stringValue": "Get"}},
						{"key": "peer.service", "value": map[string]any{"stringValue": "orders-api"}},
					},
				}}}},
			},
		},
	}
	resp, ingest := doJSON(t, http.MethodPost, ts.URL+"/v1/traces", otlpPayload)
	if resp.StatusCode != 200 || ingest["edges_recorded"].(float64) < 1 {
		t.Fatalf("otlp ingest: %d %+v", resp.StatusCode, ingest)
	}

	// 5. Check breaking gRPC wire change (int64 -> sint64) -> MUST block on OTLP-discovered checkout-svc!
	protoBreak := `syntax = "proto3"; package orders.v1; message GetReq { string id = 1; } message GetResp { string id = 1; sint64 total = 2; } service Orders { rpc Get(GetReq) returns (GetResp); }`
	resp, chk := doJSON(t, http.MethodPost, ts.URL+"/api/v1/services/"+ordersID+"/check", map[string]any{
		"interfaces": []map[string]any{{
			"interface_name": "orders-grpc",
			"protocol":       "grpc",
			"raw_spec":       protoBreak,
		}},
	})
	if resp.StatusCode != 200 || chk["safe_to_ship"].(bool) {
		t.Fatalf("expected breaking check against OTLP consumer: %d %+v", resp.StatusCode, chk)
	}

	// 6. Query embedded MCP HTTP server (`tools/call` -> `tessera_service_map`)
	resp, mcpOut := doJSON(t, http.MethodPost, ts.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": "tessera_service_map", "arguments": map[string]any{}},
	})
	if resp.StatusCode != 200 || mcpOut["result"] == nil {
		t.Fatalf("mcp tool call failed: %d %+v", resp.StatusCode, mcpOut)
	}
}

func TestReposDiscoveryStatsAndDocsEndpoints(t *testing.T) {
	ts := setupTestServer(t)

	// 1. Create team
	resp, team := doJSON(t, http.MethodPost, ts.URL+"/api/v1/teams", map[string]any{
		"name": "Commerce",
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create team: %d %+v", resp.StatusCode, team)
	}
	teamID := team["id"].(string)

	// 2. Build a local repo directory to test /api/v1/discover/scan & /api/v1/repos/{id}/sync
	repoDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(repoDir, "services", "orders-api"), 0o755)
	_ = os.MkdirAll(filepath.Join(repoDir, "services", "checkout-svc"), 0o755)
	_ = os.WriteFile(filepath.Join(repoDir, "docker-compose.yml"), []byte(`
services:
  orders-api:
    build: ./services/orders-api
  checkout-svc:
    build: ./services/checkout-svc
    depends_on:
      - orders-api
`), 0o600)
	_ = os.WriteFile(filepath.Join(repoDir, "services", "orders-api", "openapi.yaml"), []byte(`
openapi: 3.0.3
info:
  title: Orders API
  version: "1.0.0"
paths:
  /orders/{id}:
    get:
      responses:
        "200":
          description: OK
`), 0o600)

	// 3. Dry-run scan
	resp, scanDry := doJSON(t, http.MethodPost, ts.URL+"/api/v1/discover/scan", map[string]any{
		"path":        repoDir,
		"auto_import": false,
	})
	if resp.StatusCode != 200 || scanDry["imported"].(bool) {
		t.Fatalf("dry scan failed: %d %+v", resp.StatusCode, scanDry)
	}
	if len(scanDry["services"].([]any)) != 2 || len(scanDry["specs"].([]any)) != 1 {
		t.Fatalf("unexpected dry scan results: %+v", scanDry)
	}

	// 4. Register repo, update it, and trigger sync
	resp, repoObj := doJSON(t, http.MethodPost, ts.URL+"/api/v1/repos", map[string]any{
		"name":                  "acme/commerce",
		"git_url":               repoDir,
		"owner_team_id":         teamID,
		"poll_interval_seconds": 120,
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create repo: %d %+v", resp.StatusCode, repoObj)
	}
	repoID := repoObj["id"].(string)

	resp, patched := doJSON(t, http.MethodPatch, ts.URL+"/api/v1/repos/"+repoID, map[string]any{
		"poll_interval_seconds": 240,
	})
	if resp.StatusCode != 200 || patched["poll_interval_seconds"].(float64) != 240 {
		t.Fatalf("patch repo: %d %+v", resp.StatusCode, patched)
	}

	resp, syncRep := doJSON(t, http.MethodPost, ts.URL+"/api/v1/repos/"+repoID+"/sync", nil)
	if resp.StatusCode != 200 || syncRep["contracts_published"].(float64) != 1 || syncRep["dependencies_inferred"].(float64) != 1 {
		t.Fatalf("sync repo: %d %+v", resp.StatusCode, syncRep)
	}

	// 5. Simulate an OTLP trace (default body + custom body)
	resp, sim1 := doJSON(t, http.MethodPost, ts.URL+"/api/v1/discover/simulate-trace", map[string]any{})
	if resp.StatusCode != 200 || sim1["spans_processed"].(float64) != 2 || sim1["edges_recorded"].(float64) != 1 {
		t.Fatalf("simulate default trace: %d %+v", resp.StatusCode, sim1)
	}
	resp, sim2 := doJSON(t, http.MethodPost, ts.URL+"/api/v1/discover/simulate-trace", map[string]any{
		"consumer_service": "web-bff",
		"producer_service": "orders-api",
		"operation":        "GET /orders/{id}",
		"protocol":         "openapi",
		"latency_ms":       28.5,
		"status_code":      200,
	})
	if resp.StatusCode != 200 || sim2["edges_recorded"].(float64) != 1 {
		t.Fatalf("simulate custom trace: %d %+v", resp.StatusCode, sim2)
	}

	// 6. Promote edge to declared dependency & verify audit event
	resp, promoted := doJSON(t, http.MethodPost, ts.URL+"/api/v1/discover/promote-edge", map[string]any{
		"consumer_service_id": "web-bff",
		"producer_service_id": "orders-api",
		"operation_key":       "GET /orders/{id}",
		"used_fields":         []string{"id"},
	})
	if resp.StatusCode != 201 || promoted["source"] != "declared" {
		t.Fatalf("promote edge: %d %+v", resp.StatusCode, promoted)
	}

	resp, auditRes := doJSON(t, http.MethodGet, ts.URL+"/api/v1/audit?action=dependency.promoted", nil)
	if resp.StatusCode != 200 || len(auditRes["events"].([]any)) != 1 {
		t.Fatalf("expected dependency.promoted audit event: %d %+v", resp.StatusCode, auditRes)
	}

	// 7. Stats endpoint
	resp, stats := doJSON(t, http.MethodGet, ts.URL+"/api/v1/stats", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("stats: %d %+v", resp.StatusCode, stats)
	}
	if stats["repos"].(float64) != 1 || stats["services"].(float64) < 3 || stats["observed_calls"].(float64) < 2 {
		t.Fatalf("unexpected stats payload: %+v", stats)
	}

	// 8. Delete repo
	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/repos/"+repoID, nil)
	delResp, err := http.DefaultClient.Do(req)
	if err != nil || delResp.StatusCode != 204 {
		t.Fatalf("delete repo: status=%d err=%v", delResp.StatusCode, err)
	}
	_ = delResp.Body.Close()

	// 9. GET /docs HTML & GET /openapi.yaml parseable by Tessera's OpenAPI engine
	docsResp, err := http.Get(ts.URL + "/docs")
	if err != nil || docsResp.StatusCode != 200 {
		t.Fatalf("GET /docs failed: %v", err)
	}
	docsBytes, _ := io.ReadAll(docsResp.Body)
	_ = docsResp.Body.Close()
	if !strings.Contains(string(docsBytes), "#09090b") || !strings.Contains(string(docsBytes), "#5eead4") || !strings.Contains(string(docsBytes), "/api/v1/repos") {
		t.Fatalf("unexpected /docs HTML content")
	}

	specResp, err := http.Get(ts.URL + "/openapi.yaml")
	if err != nil || specResp.StatusCode != 200 {
		t.Fatalf("GET /openapi.yaml failed: %v", err)
	}
	specBytes, _ := io.ReadAll(specResp.Body)
	_ = specResp.Body.Close()
	parsed, err := openapi.New().Parse(string(specBytes))
	if err != nil || len(parsed.Operations) < 20 {
		t.Fatalf("expected valid OpenAPI 3.0.3 spec with >=20 ops, got ops=%d err=%v", len(parsed.Operations), err)
	}
}

func TestTeamlessAPIAndZeroConfigScanAndSimulateInfra(t *testing.T) {
	ts := setupTestServer(t)

	// 1. Create a service with NO owner_team_id and ZERO teams in the system!
	resp, svc := doJSON(t, http.MethodPost, ts.URL+"/api/v1/services", map[string]any{
		"name":     "solo-api",
		"kind":     "service",
		"language": "go",
		"runtime_needs": map[string]any{
			"env_vars":       []string{"DATABASE_URL"},
			"databases":      []string{"postgres"},
			"exposed_routes": []string{"GET /ping"},
		},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for teamless service, got %d: %+v", resp.StatusCode, svc)
	}
	if svc["kind"] != "service" || svc["language"] != "go" || svc["owner_team_id"] != "" {
		t.Fatalf("unexpected teamless service response: %+v", svc)
	}

	// 2. Create a repo with NO owner_team_id!
	repoDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(repoDir, "services", "billing-api"), 0o755)
	_ = os.WriteFile(filepath.Join(repoDir, "services", "billing-api", "go.mod"), []byte("module github.com/acme/billing-api\nrequire github.com/jackc/pgx/v5 v5.5.0\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repoDir, "services", "billing-api", "main.go"), []byte(`package main
import ("net/http"; "os")
func main() {
	_ = os.Getenv("DATABASE_URL")
	_ = os.Getenv("STRIPE_API_KEY")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /invoices", nil)
}
`), 0o600)

	resp, repo := doJSON(t, http.MethodPost, ts.URL+"/api/v1/repos", map[string]any{
		"name":    "zero-team/billing",
		"git_url": repoDir,
	})
	if resp.StatusCode != http.StatusCreated || repo["owner_team_id"] != "" {
		t.Fatalf("expected 201 for teamless repo, got %d: %+v", resp.StatusCode, repo)
	}

	// 3. Zero-config /api/v1/discover/scan with auto_import + contract synthesis (still 0 teams!)
	resp, scanRes := doJSON(t, http.MethodPost, ts.URL+"/api/v1/discover/scan", map[string]any{
		"path":                 repoDir,
		"auto_import":          true,
		"synthesize_contracts": true,
	})
	if resp.StatusCode != http.StatusOK || !scanRes["imported"].(bool) {
		t.Fatalf("scan import failed: %d %+v", resp.StatusCode, scanRes)
	}
	if len(scanRes["specs"].([]any)) != 1 {
		t.Fatalf("expected 1 synthesized OpenAPI spec, got %+v", scanRes["specs"])
	}

	// 4. Simulate OTLP traces for database, queue, external, and multi-hop include_infra
	resp, simDB := doJSON(t, http.MethodPost, ts.URL+"/api/v1/discover/simulate-trace", map[string]any{
		"consumer_service": "billing-api",
		"producer_service": "postgresql:billing",
		"kind":             "database",
		"operation":        "SELECT invoices",
		"latency_ms":       9.5,
	})
	if resp.StatusCode != http.StatusOK || simDB["edges_recorded"].(float64) != 1 {
		t.Fatalf("simulate database trace failed: %d %+v", resp.StatusCode, simDB)
	}

	resp, simMulti := doJSON(t, http.MethodPost, ts.URL+"/api/v1/discover/simulate-trace", map[string]any{
		"consumer_service": "web-bff",
		"producer_service": "orders-api",
		"include_infra":    true,
	})
	if resp.StatusCode != http.StatusOK || simMulti["spans_processed"].(float64) != 4 || simMulti["edges_recorded"].(float64) != 3 {
		t.Fatalf("simulate multi-hop infra trace failed: %d %+v", resp.StatusCode, simMulti)
	}

	// 5. Verify topology contains service, database, queue, and external nodes AND 0 teams!
	resp, topo := doJSON(t, http.MethodGet, ts.URL+"/api/v1/topology", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get topology failed: %d", resp.StatusCode)
	}
	kindCounts := map[string]int{}
	for _, raw := range topo["nodes"].([]any) {
		n := raw.(map[string]any)
		kindCounts[n["kind"].(string)]++
	}
	if kindCounts["service"] < 2 || kindCounts["database"] < 2 || kindCounts["queue"] < 1 || kindCounts["external"] < 1 {
		t.Fatalf("expected all 4 node kinds in topology, got counts=%+v", kindCounts)
	}

	resp, teamsResp := doJSON(t, http.MethodGet, ts.URL+"/api/v1/teams", nil)
	if resp.StatusCode != http.StatusOK || len(teamsResp["teams"].([]any)) != 0 {
		t.Fatalf("expected 0 teams in DB after zero-config workflow, got %+v", teamsResp)
	}
}
