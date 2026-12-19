package api

import (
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
	mux.HandleFunc("POST /api/v1/repos", s.adminOnly(s.handleCreateRepo))
	mux.HandleFunc("GET /api/v1/repos/{id}", s.handleGetRepo)
	mux.HandleFunc("PATCH /api/v1/repos/{id}", s.adminOnly(s.handleUpdateRepo))
	mux.HandleFunc("DELETE /api/v1/repos/{id}", s.handleDeleteRepo)
	mux.HandleFunc("POST /api/v1/repos/{id}/sync", s.adminOnly(s.handleSyncRepo))
	mux.HandleFunc("POST /api/v1/discover/scan", s.adminOnly(s.handleDiscoverScan))
	mux.HandleFunc("POST /api/v1/discover/relink", s.adminOnly(s.handleDiscoverRelink))
	mux.HandleFunc("POST /api/v1/discover/docker", s.adminOnly(s.handleDiscoverDocker))
	mux.HandleFunc("POST /api/v1/discover/k8s", s.adminOnly(s.handleDiscoverK8s))
	mux.HandleFunc("POST /api/v1/discover/k8s/snapshot", s.handleKubernetesSnapshot)
	mux.HandleFunc("POST /api/v1/discover/promote-edge", s.handlePromoteEdge)
	mux.HandleFunc("POST /api/v1/discover/simulate-trace", s.adminOnly(s.handleSimulateTrace))

	// Teams
	mux.HandleFunc("GET /api/v1/teams", s.handleListTeams)
	mux.HandleFunc("POST /api/v1/teams", s.adminOnly(s.handleCreateTeam))
	mux.HandleFunc("GET /api/v1/teams/{id}", s.handleGetTeam)
	mux.HandleFunc("PATCH /api/v1/teams/{id}", s.handleUpdateTeam)

	// Services & Interfaces
	mux.HandleFunc("GET /api/v1/services", s.handleListServices)
	mux.HandleFunc("POST /api/v1/services", s.handleCreateService)
	mux.HandleFunc("GET /api/v1/services/{id}", s.handleGetService)
	mux.HandleFunc("GET /api/v1/services/{id}/pending-reviews", s.handleConsumerInbox)
	mux.HandleFunc("PATCH /api/v1/services/{id}", s.handleUpdateService)
	mux.HandleFunc("DELETE /api/v1/services/{id}", s.handleDeleteService)
	mux.HandleFunc("GET /api/v1/services/{id}/interfaces", s.handleListInterfaces)
	mux.HandleFunc("POST /api/v1/services/{id}/interfaces", s.handleCreateInterface)

	// Contracts, Check (PR gate), Publish (Atomic ChangeSets), Stateless Diff
	mux.HandleFunc("POST /api/v1/services/{id}/check", s.handleCheckService)
	mux.HandleFunc("POST /api/v1/services/{id}/publish", s.handlePublishService)
	mux.HandleFunc("GET /api/v1/interfaces/{id}/contracts", s.handleListContracts)
	mux.HandleFunc("GET /api/v1/contracts/{id}", s.handleGetContract)
	mux.HandleFunc("GET /api/v1/contracts/{contract}/release", s.handleGetReceipt)
	mux.HandleFunc("GET /api/v1/contracts/{contract}/release-status", s.handleReleaseStatus)
	mux.HandleFunc("GET /api/v1/contracts/{contract}/transition", s.handleTransition)
	mux.HandleFunc("GET /api/v1/contracts/{contract}/rollout", s.handleRollout)
	mux.HandleFunc("GET /api/v1/contracts/{contract}/rollout/events/{event}", s.handleRolloutArchive)
	mux.HandleFunc("POST /api/v1/contracts/{contract}/rollout", s.handleProposeRollout)
	mux.HandleFunc("POST /api/v1/contracts/{contract}/rollout/respond", s.handleRespondRollout)
	mux.HandleFunc("GET /api/v1/changesets/{review}/release", s.handleGetReceipt)
	mux.HandleFunc("GET /api/v1/releases/{receipt}", s.handleGetReceipt)
	mux.HandleFunc("POST /api/v1/diff", s.handleStatelessDiff)

	// Service Topology, Blast Radius, Drift & Dependencies
	mux.HandleFunc("GET /api/v1/topology", s.handleTopology)
	mux.HandleFunc("GET /api/v1/topology/blast-radius/{id}", s.handleBlastRadius)
	mux.HandleFunc("GET /api/v1/topology/drift", s.handleDrift)
	mux.HandleFunc("GET /api/v1/dependencies", s.handleListDependencies)
	mux.HandleFunc("GET /api/v1/dependencies/{id}/agreement", s.handleAgreement)
	mux.HandleFunc("POST /api/v1/dependencies", s.handleUpsertDependency)
	mux.HandleFunc("POST /api/v1/dependencies/{id}/release-condition", s.handleReleaseCondition)
	mux.HandleFunc("DELETE /api/v1/dependencies/{id}", s.handleDeleteDependency)

	// Atomic ChangeSets & Consumer Acknowledgments
	mux.HandleFunc("GET /api/v1/changesets", s.handleListChangeSets)
	mux.HandleFunc("GET /api/v1/changesets/{id}", s.handleGetChangeSet)
	mux.HandleFunc("GET /api/v1/changesets/{id}/consumers/{consumerID}", s.handleConsumerReview)
	mux.HandleFunc("POST /api/v1/changesets/{id}/acknowledge", s.handleAcknowledgeChangeSet)
	mux.HandleFunc("POST /api/v1/changesets/{id}/approve-with-evidence", s.handleAcknowledgeChangeSet)
	mux.HandleFunc("POST /api/v1/changesets/{id}/finalize", s.handleFinalizeChangeSet)
	mux.HandleFunc("POST /api/v1/changesets/{id}/force-publish", s.handleForcePublishChangeSet)
	mux.HandleFunc("POST /api/v1/changesets/{id}/rebase/preview", s.handleRebasePreview)
	mux.HandleFunc("POST /api/v1/changesets/{id}/rebase", s.handleRebaseChangeSet)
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

	return s.withRecovery(s.withCORS(s.withAuth(mux)))
}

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
		if len(s.cfg.CORSAllowedOrigins) == 0 {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		} else {
			allowAll := false
			reqOrigin := r.Header.Get("Origin")
			matched := false
			for _, allowed := range s.cfg.CORSAllowedOrigins {
				if allowed == "*" {
					allowAll = true
					break
				}
				if reqOrigin != "" && allowed == reqOrigin {
					matched = true
					break
				}
			}
			if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else {
				w.Header().Add("Vary", "Origin")
				if matched {
					w.Header().Set("Access-Control-Allow-Origin", reqOrigin)
				}
			}
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key, MCP-Protocol-Version")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Global discovery writes can replace evidence for many different owners.
func (s *Server) adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.isAdmin(r) {
			writeErr(w, domain.ErrForbidden)
			return
		}
		next(w, r)
	}
}

func (s *Server) isAdmin(r *http.Request) bool {
	p, ok := domain.Caller(r.Context())
	return s.cfg.AuthDisabled || (ok && p.Admin)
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
			if strings.HasPrefix(r.URL.Path, "/api/v1/dependencies/") {
				// The handler checks the declaration owner under the producer lock.
				required = "write"
			}
		}
		if r.URL.Path == "/mcp" {
			required = "read"
		}
		if !hasScope(key.Scopes, required) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "insufficient scope"})
			return
		}
		_ = s.store.TouchAPIKey(r.Context(), key.ID, time.Now().UTC())
		ctx := domain.WithPrincipal(r.Context(), domain.Principal{
			KeyID: key.ID, TeamID: key.TeamID, Admin: hasScope(key.Scopes, "admin"),
			Agent: key.AgentName != "" || key.AgentFramework != "",
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		s.logger.Error("health check failed", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unhealthy", "error": "database unavailable"})
		return
	}
	health := map[string]any{"status": "ok", "version": config.Version, "dialect": s.store.Dialect()}
	if s.cfg.Explore != nil {
		health["explore"] = s.cfg.Explore
	}
	writeJSON(w, http.StatusOK, health)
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

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 8*1024*1024))
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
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
	msg := err.Error()
	if status == http.StatusInternalServerError && appErr == nil {
		slog.Error("internal API error", "error", err)
		msg = "internal server error"
	}
	writeJSON(w, status, map[string]any{"code": code, "error": msg})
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
