package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/topology"
	"github.com/ashita-ai/tessera/internal/ui"
)

// Server wires all HTTP endpoints: REST v1 API, OTLP/HTTP traces, MCP HTTP, health, docs, and embedded SPA UI.
type Server struct {
	cfg         config.Config
	store       store.Store
	engines     *engine.Registry
	coordinator *coordinator.Coordinator
	otlp        *topology.OTLPReceiver
	graph       *topology.GraphBuilder
	drift       *topology.DriftAnalyzer
	mcpServer   *mcp.Server
	syncer      *discovery.GitSyncer
	logger      *slog.Logger
	handler     http.Handler
}

// NewServer constructs an HTTP API server.
func NewServer(
	cfg config.Config,
	st store.Store,
	reg *engine.Registry,
	coord *coordinator.Coordinator,
	otlpRx *topology.OTLPReceiver,
	mcpSrv *mcp.Server,
	syncer *discovery.GitSyncer,
	logger *slog.Logger,
) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	if syncer == nil {
		syncer = discovery.NewGitSyncer(st, coord, "", logger)
	}
	s := &Server{
		cfg:         cfg,
		store:       st,
		engines:     reg,
		coordinator: coord,
		otlp:        otlpRx,
		graph:       topology.NewGraphBuilder(st),
		drift:       topology.NewDriftAnalyzer(st, cfg.ZombieWindow),
		mcpServer:   mcpSrv,
		syncer:      syncer,
		logger:      logger,
	}
	s.handler = s.buildRouter()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) buildRouter() http.Handler {
	mux := http.NewServeMux()

	// Health, Docs, OpenAPI, OTLP HTTP receiver & MCP HTTP endpoint
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /docs", s.handleDocsHTML)
	mux.HandleFunc("GET /openapi.yaml", s.handleOpenAPIYAML)
	mux.HandleFunc("POST /v1/traces", s.handleOTLPTraces)
	if s.mcpServer != nil {
		mux.Handle("POST /mcp", s.mcpServer)
	}

	// Platform Stats
	mux.HandleFunc("GET /api/v1/stats", s.handleStats)

	// Repositories & Auto-Discovery
	mux.HandleFunc("GET /api/v1/repos", s.handleListRepos)
	mux.HandleFunc("POST /api/v1/repos", s.handleCreateRepo)
	mux.HandleFunc("GET /api/v1/repos/{id}", s.handleGetRepo)
	mux.HandleFunc("PATCH /api/v1/repos/{id}", s.handleUpdateRepo)
	mux.HandleFunc("DELETE /api/v1/repos/{id}", s.handleDeleteRepo)
	mux.HandleFunc("POST /api/v1/repos/{id}/sync", s.handleSyncRepo)
	mux.HandleFunc("POST /api/v1/discover/scan", s.handleDiscoverScan)
	mux.HandleFunc("POST /api/v1/discover/docker", s.handleDiscoverDocker)
	mux.HandleFunc("POST /api/v1/discover/k8s", s.handleDiscoverK8s)
	mux.HandleFunc("POST /api/v1/discover/promote-edge", s.handlePromoteEdge)
	mux.HandleFunc("POST /api/v1/discover/simulate-trace", s.handleSimulateTrace)

	// Teams
	mux.HandleFunc("GET /api/v1/teams", s.handleListTeams)
	mux.HandleFunc("POST /api/v1/teams", s.handleCreateTeam)
	mux.HandleFunc("GET /api/v1/teams/{id}", s.handleGetTeam)
	mux.HandleFunc("PATCH /api/v1/teams/{id}", s.handleUpdateTeam)

	// Services & Interfaces
	mux.HandleFunc("GET /api/v1/services", s.handleListServices)
	mux.HandleFunc("POST /api/v1/services", s.handleCreateService)
	mux.HandleFunc("GET /api/v1/services/{id}", s.handleGetService)
	mux.HandleFunc("PATCH /api/v1/services/{id}", s.handleUpdateService)
	mux.HandleFunc("DELETE /api/v1/services/{id}", s.handleDeleteService)
	mux.HandleFunc("GET /api/v1/services/{id}/interfaces", s.handleListInterfaces)
	mux.HandleFunc("POST /api/v1/services/{id}/interfaces", s.handleCreateInterface)

	// Contracts, Check (PR gate), Publish (Atomic ChangeSets), Stateless Diff
	mux.HandleFunc("POST /api/v1/services/{id}/check", s.handleCheckService)
	mux.HandleFunc("POST /api/v1/services/{id}/publish", s.handlePublishService)
	mux.HandleFunc("GET /api/v1/interfaces/{id}/contracts", s.handleListContracts)
	mux.HandleFunc("GET /api/v1/contracts/{id}", s.handleGetContract)
	mux.HandleFunc("POST /api/v1/diff", s.handleStatelessDiff)

	// Service Topology, Blast Radius, Drift & Dependencies
	mux.HandleFunc("GET /api/v1/topology", s.handleTopology)
	mux.HandleFunc("GET /api/v1/topology/blast-radius/{id}", s.handleBlastRadius)
	mux.HandleFunc("GET /api/v1/topology/drift", s.handleDrift)
	mux.HandleFunc("GET /api/v1/dependencies", s.handleListDependencies)
	mux.HandleFunc("POST /api/v1/dependencies", s.handleUpsertDependency)
	mux.HandleFunc("DELETE /api/v1/dependencies/{id}", s.handleDeleteDependency)

	// Atomic ChangeSets & Consumer Acknowledgments
	mux.HandleFunc("GET /api/v1/changesets", s.handleListChangeSets)
	mux.HandleFunc("GET /api/v1/changesets/{id}", s.handleGetChangeSet)
	mux.HandleFunc("POST /api/v1/changesets/{id}/acknowledge", s.handleAcknowledgeChangeSet)
	mux.HandleFunc("POST /api/v1/changesets/{id}/force-publish", s.handleForcePublishChangeSet)
	mux.HandleFunc("POST /api/v1/changesets/{id}/refresh", s.handleRefreshChangeSet)
	mux.HandleFunc("POST /api/v1/changesets/{id}/withdraw", s.handleWithdrawChangeSet)

	// Audit Log, API Keys, Webhooks
	mux.HandleFunc("GET /api/v1/audit", s.handleListAudit)
	mux.HandleFunc("GET /api/v1/api-keys", s.handleListAPIKeys)
	mux.HandleFunc("POST /api/v1/api-keys", s.handleCreateAPIKey)
	mux.HandleFunc("DELETE /api/v1/api-keys/{id}", s.handleRevokeAPIKey)
	mux.HandleFunc("GET /api/v1/webhooks", s.handleListWebhooks)
	mux.HandleFunc("POST /api/v1/webhooks", s.handleCreateWebhook)
	mux.HandleFunc("DELETE /api/v1/webhooks/{id}", s.handleDeleteWebhook)

	// Embedded Web UI SPA
	mux.Handle("/", ui.Handler())

	return s.withCORS(s.withAuth(s.withRecovery(mux)))
}

type authCtxKey struct{}

func (s *Server) withRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("panic recovered", "panic", rec, "path", r.URL.Path)
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal server error"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := "*"
		if len(s.cfg.CORSAllowedOrigins) > 0 {
			origin = s.cfg.CORSAllowedOrigins[0]
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) isAdmin(r *http.Request) bool {
	key, ok := r.Context().Value(authCtxKey{}).(*domain.APIKey)
	return s.cfg.AuthDisabled || (ok && hasScope(key.Scopes, "admin"))
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.AuthDisabled || (!strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/mcp") {
			next.ServeHTTP(w, r)
			return
		}
		rawKey := extractAPIKey(r)
		if rawKey == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing API key"})
			return
		}
		hash := sha256Hex(rawKey)
		key, err := s.store.GetAPIKeyByHash(r.Context(), hash)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid API key"})
			return
		}
		if key.RevokedAt != nil || (key.ExpiresAt != nil && time.Now().UTC().After(*key.ExpiresAt)) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "API key revoked or expired"})
			return
		}
		required := "read"
		switch r.Method {
		case http.MethodPost, http.MethodPatch, http.MethodPut:
			required = "write"
		case http.MethodDelete:
			required = "admin"
		}
		if r.URL.Path == "/mcp" {
			required = "read"
		}
		if !hasScope(key.Scopes, required) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "insufficient scope"})
			return
		}
		_ = s.store.TouchAPIKey(r.Context(), key.ID, time.Now().UTC())
		ctx := context.WithValue(r.Context(), authCtxKey{}, key)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unhealthy", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"version": config.Version,
		"dialect": s.store.Dialect(),
	})
}

// handleOTLPTraces ingests OTLP/HTTP traces in either protobuf or JSON encoding.
func (s *Server) handleOTLPTraces(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 16*1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "read body failed"})
		return
	}
	var req coltracepb.ExportTraceServiceRequest
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") || (len(body) > 0 && body[0] == '{') {
		if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(body, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid OTLP JSON: " + err.Error()})
			return
		}
	} else {
		if err := proto.Unmarshal(body, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid OTLP protobuf: " + err.Error()})
			return
		}
	}
	summary, err := s.otlp.IngestRequest(r.Context(), &req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func extractAPIKey(r *http.Request) string {
	if k := strings.TrimSpace(r.Header.Get("X-API-Key")); k != "" {
		return k
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func hasScope(scopes []string, required string) bool {
	for _, s := range scopes {
		if s == "admin" || s == required || (required == "read" && s == "write") {
			return true
		}
	}
	return false
}

func sha256Hex(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

func randomToken(prefix string) string {
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	return prefix + hex.EncodeToString(buf)
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 8*1024*1024))
	if err := dec.Decode(dst); err != nil {
		return domain.InvalidInput("invalid JSON payload: " + err.Error())
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return domain.InvalidInput("expected a single JSON payload within 8 MiB")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	code := "INTERNAL_ERROR"
	switch {
	case errors.Is(err, domain.ErrNotFound):
		status = http.StatusNotFound
		code = "NOT_FOUND"
	case errors.Is(err, domain.ErrConflict):
		status = http.StatusConflict
		code = "CONFLICT"
	case errors.Is(err, domain.ErrInvalidInput), errors.Is(err, domain.ErrUnsupportedProtocol):
		status = http.StatusBadRequest
		code = "INVALID_INPUT"
	case errors.Is(err, domain.ErrUnauthorized):
		status = http.StatusUnauthorized
		code = "UNAUTHORIZED"
	case errors.Is(err, domain.ErrForbidden):
		status = http.StatusForbidden
		code = "FORBIDDEN"
	}
	var appErr *domain.AppError
	if errors.As(err, &appErr) && appErr.Code != "" {
		code = appErr.Code
	}
	writeJSON(w, status, map[string]any{"code": code, "error": err.Error()})
}

func queryInt(r *http.Request, key string, fallback int) int {
	v := strings.TrimSpace(r.URL.Query().Get(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}
