package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestDemoLoopbackAddress(t *testing.T) {
	for addr, want := range map[string]string{
		"localhost:9440": "127.0.0.1:9440",
		"127.0.0.1:0":    "127.0.0.1:0",
		"127.0.0.2:8000": "127.0.0.2:8000",
		"[::1]:9441":     "[::1]:9441",
	} {
		cfg, err := demoConfig(addr)
		if err != nil || cfg.HTTPAddr != want {
			t.Errorf("demo %q: got %q, %v", addr, cfg.HTTPAddr, err)
		}
	}
	for _, addr := range []string{
		"", ":9440", "0.0.0.0:9440", "[::]:9440", "192.0.2.1:9440", "demo.example:9440",
		"127.0.0.1", "localhost:", "localhost:http", "127.0.0.1:65536",
	} {
		if _, err := demoConfig(addr); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("expected actionable address error for %q, got %v", addr, err)
		}
	}
}

func TestDemoHostAndOrigin(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	const addr = "127.0.0.1:51234"
	for _, tc := range []struct {
		method, listener, host, origin, site string
		want                                 int
	}{
		{"GET", addr, addr, "", "cross-site", 200}, // Open a link without an Origin.
		{"POST", addr, addr, "http://" + addr, "same-origin", 200},
		{"POST", addr, "localhost:51234", "http://localhost:51234", "same-origin", 200},
		{"POST", addr, "localhost:51234", "", "", 200}, // CLI
		{"POST", "[::1]:9440", "[::1]:9440", "http://[::1]:9440", "same-origin", 200},
		{"POST", "127.0.0.1:80", "127.0.0.1", "http://127.0.0.1", "same-origin", 200},
		{"GET", addr, "demo.example:51234", "", "", 403},
		{"GET", addr, "localhost:9440", "", "", 403},
		{"GET", addr, addr, "https://other.example", "", 403},
		{"POST", addr, addr, "http://localhost:51234", "same-site", 403},
		{"POST", addr, addr, "null", "", 403},
		{"POST", addr, addr, "", "cross-site", 403},
		{"OPTIONS", addr, addr, "http://other.example", "", 403},
	} {
		req := httptest.NewRequest(tc.method, "http://"+tc.host+"/api/v1/services", nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.site != "" {
			req.Header.Set("Sec-Fetch-Site", tc.site)
		}
		rec := httptest.NewRecorder()
		localDemoHandler(tc.listener, ok).ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%+v: got status %d", tc, rec.Code)
		}
	}
}

func TestDemoIsolatedReview(t *testing.T) {
	t.Setenv("AUTH_DISABLED", "false")
	t.Setenv("DATABASE_URL", "postgres://unused.invalid/db")
	t.Setenv("TESSERA_OTLP_GRPC_ADDR", ":4317")
	t.Setenv("ALLOW_PRIVATE_WEBHOOKS", "true")
	t.Setenv("TESSERA_ZERO_TRAFFIC_AUTOPASS", "true")
	t.Setenv("CORS_ALLOWED_ORIGINS", "*")

	cfg, err := demoConfig("127.0.0.1:9440")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != "sqlite://:memory:" || !cfg.AuthDisabled || cfg.OTLPGRPCAddr != "off" ||
		cfg.AllowPrivateWebhooks || cfg.AllowZeroTrafficAutoPass || len(cfg.CORSAllowedOrigins) != 0 {
		t.Fatal("demo inherited deployment settings")
	}
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := newEngineRegistry()
	coord := coordinator.New(st, reg, nil, cfg.AllowZeroTrafficAutoPass)
	if err := SeedDemo(ctx, st, coord); err != nil {
		t.Fatal(err)
	}
	newAPI := func(c config.Config) http.Handler {
		return api.NewServer(c, st, reg, coord, nil, nil, nil, nil)
	}
	const listURL = "http://localhost:9440/api/v1/changesets?status=pending"
	rec := httptest.NewRecorder()
	newAPI(config.LoadFromEnv()).ServeHTTP(rec, httptest.NewRequest("GET", listURL, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("ordinary server with seeded data: got %d, want 401", rec.Code)
	}

	demo := localDemoHandler(cfg.HTTPAddr, newAPI(cfg))
	rec = httptest.NewRecorder()
	demo.ServeHTTP(rec, httptest.NewRequest("GET", listURL, nil))
	var list struct {
		ChangeSets []domain.ChangeSet `json:"changesets"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil ||
		len(list.ChangeSets) != 1 || len(list.ChangeSets[0].AffectedServices) != 1 {
		t.Fatalf("demo CLI could not list seeded review: %d %s", rec.Code, rec.Body)
	}
	review := list.ChangeSets[0]
	origin := "http://" + cfg.HTTPAddr
	body := fmt.Sprintf(`{"consumer_service_id":%q,"response":"approved","actor":"demo"}`, review.AffectedServices[0].ServiceID)
	req := httptest.NewRequest("POST", origin+"/api/v1/changesets/"+review.ID+"/acknowledge", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	rec = httptest.NewRecorder()
	demo.ServeHTTP(rec, req)
	var result struct {
		ChangeSet domain.ChangeSet `json:"changeset"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.ChangeSet.Status != domain.ChangeSetPublished {
		t.Fatalf("browser approval failed: %d %s", rec.Code, rec.Body)
	}
}
