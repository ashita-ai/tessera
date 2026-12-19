package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/notify"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

func newHardeningServer(t *testing.T, cfg config.Config) (*api.Server, *sqlstore.SQLStore) {
	t.Helper()
	st, err := sqlstore.Open(context.Background(), "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := engine.NewRegistry(openapi.New())
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := notify.NewDispatcher(st, "", nil, true)
	coord := coordinator.New(st, reg, disp, false)
	otlpRx := topology.NewOTLPReceiver(st)
	mcpSrv := mcp.NewServer(st, coord, cfg.ZombieWindow)
	syncer := discovery.NewGitSyncer(st, coord, filepath.Join(t.TempDir(), "repo-cache"), logger)
	return api.NewServer(cfg, st, reg, coord, otlpRx, mcpSrv, syncer, logger), st
}

func TestCORSMultiOriginAndVary(t *testing.T) {
	cfg := config.LoadFromEnv()
	cfg.AuthDisabled = true
	cfg.CORSAllowedOrigins = []string{"https://app-a.example", "https://app-b.example"}
	srv, _ := newHardeningServer(t, cfg)

	// Second configured origin must be reflected with Vary: Origin.
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Origin", "https://app-b.example")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app-b.example" {
		t.Fatalf("expected reflected second origin, got %q", got)
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Fatalf("expected Vary: Origin, got %q", got)
	}

	// Unlisted origin must not be reflected.
	req2 := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req2.Header.Set("Origin", "https://evil.example")
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if got := rec2.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO for unlisted origin, got %q", got)
	}
	if got := rec2.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Fatalf("expected Vary: Origin on rejected origin, got %q", got)
	}

	// MCP endpoint must accept the second configured origin and reject an unlisted origin.
	mcpBody := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	req3 := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(mcpBody))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Origin", "https://app-b.example")
	rec3 := httptest.NewRecorder()
	srv.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected MCP 200 for second allowed origin, got %d: %s", rec3.Code, rec3.Body.String())
	}

	req4 := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(mcpBody))
	req4.Header.Set("Content-Type", "application/json")
	req4.Header.Set("Origin", "https://evil.example")
	rec4 := httptest.NewRecorder()
	srv.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusForbidden {
		t.Fatalf("expected MCP 403 for unlisted origin, got %d", rec4.Code)
	}
}

func TestListAPIKeysScopedToCallerTeam(t *testing.T) {
	cfg := config.LoadFromEnv()
	cfg.AuthDisabled = false
	srv, st := newHardeningServer(t, cfg)
	ctx := context.Background()

	teamA := &domain.Team{Name: "Team A"}
	teamB := &domain.Team{Name: "Team B"}
	if err := st.CreateTeam(ctx, teamA); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTeam(ctx, teamB); err != nil {
		t.Fatal(err)
	}

	seedKey := func(raw, name, teamID string, scopes []string) {
		sum := sha256.Sum256([]byte(raw))
		if err := st.CreateAPIKey(ctx, &domain.APIKey{
			KeyHash:   hex.EncodeToString(sum[:]),
			KeyPrefix: raw[:12],
			Name:      name,
			TeamID:    teamID,
			Scopes:    scopes,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedKey("tsr_team_a_reader_token", "team-a-reader", teamA.ID, []string{"read"})
	seedKey("tsr_team_b_writer_token", "team-b-writer", teamB.ID, []string{"write"})
	seedKey("tsr_admin_master_token0", "admin-key", teamA.ID, []string{"admin"})

	// Non-admin Team A reader only sees Team A keys.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/api-keys", nil)
	req.Header.Set("X-API-Key", "tsr_team_a_reader_token")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var res struct {
		APIKeys []domain.APIKey `json:"api_keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	for _, k := range res.APIKeys {
		if k.TeamID != teamA.ID {
			t.Fatalf("team A reader saw foreign team key %+v", k)
		}
	}

	// Non-admin requesting another team's keys gets 403.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/api-keys?team_id="+teamB.ID, nil)
	req2.Header.Set("X-API-Key", "tsr_team_a_reader_token")
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign team_id query, got %d", rec2.Code)
	}

	// Admin sees all teams' keys.
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/api-keys", nil)
	req3.Header.Set("X-API-Key", "tsr_admin_master_token0")
	rec3 := httptest.NewRecorder()
	srv.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected admin 200, got %d", rec3.Code)
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.APIKeys) != 3 {
		t.Fatalf("expected admin to see all 3 keys, got %d", len(res.APIKeys))
	}
}

func TestDiscoverSimulateTraceRejectsTruncatedJSON(t *testing.T) {
	cfg := config.LoadFromEnv()
	cfg.AuthDisabled = true
	srv, _ := newHardeningServer(t, cfg)

	// Truncated JSON must fail with 400 instead of silently using defaults.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/discover/simulate-trace", bytes.NewBufferString(`{"consumer_service":`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on truncated JSON, got %d: %s", rec.Code, rec.Body.String())
	}

	// Empty body remains valid and applies realistic defaults.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/discover/simulate-trace", nil)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on empty body, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func TestCreateInterfaceRejectsUnsupportedProtocols(t *testing.T) {
	cfg := config.LoadFromEnv()
	cfg.AuthDisabled = true
	srv, st := newHardeningServer(t, cfg)
	ctx := context.Background()

	team := &domain.Team{Name: "Core"}
	if err := st.CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	svc := &domain.Service{Name: "events-api", OwnerTeamID: team.ID}
	if err := st.CreateService(ctx, svc); err != nil {
		t.Fatal(err)
	}

	for _, proto := range []string{"asyncapi", "json_schema"} {
		body := `{"name":"events","protocol":"` + proto + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/services/"+svc.ID+"/interfaces", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for unsupported protocol %q, got %d: %s", proto, rec.Code, rec.Body.String())
		}
	}

	// Supported protocol still succeeds.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/services/"+svc.ID+"/interfaces", strings.NewReader(`{"name":"http","protocol":"openapi"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for openapi, got %d: %s", rec.Code, rec.Body.String())
	}
}
