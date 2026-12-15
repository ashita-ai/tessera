package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// ExploreInfo describes a local snapshot. It contains no configuration values,
// absolute paths or repository URLs.
type ExploreInfo struct {
	SessionID             string   `json:"session_id,omitempty"`
	Inputs                []string `json:"inputs,omitempty"`
	ReviewBase            string   `json:"review_base,omitempty"`
	ReviewHead            string   `json:"review_head,omitempty"`
	UnmatchedRoutes       int      `json:"unmatched_routes,omitempty"`
	CalledUnmatchedRoutes int      `json:"called_unmatched_routes,omitempty"`
	RouteMatchCount       int      `json:"route_match_count,omitempty"`
	Source                string   `json:"source"`
	Name                  string   `json:"name"`
	Services              int      `json:"services"`
	Contracts             int      `json:"contracts"`
	Dependencies          int      `json:"dependencies"`
	Warnings              []string `json:"warnings,omitempty"`
}

// Config holds runtime configuration for the Tessera server.
type Config struct {
	Explore *ExploreInfo
	// HTTPAddr is the listen address for the REST API, embedded UI, OTLP HTTP receiver, and MCP HTTP endpoint.
	HTTPAddr string
	// OTLPGRPCAddr is the listen address for the embedded OTLP gRPC trace receiver (empty to disable).
	OTLPGRPCAddr string
	// DatabaseURL selects the backing database:
	//   - sqlite://./tessera.db or sqlite://:memory: (default: sqlite://./tessera.db)
	//   - postgres://user:pass@host:5432/tessera?sslmode=disable
	DatabaseURL string
	// AuthDisabled disables API key enforcement (true by default for zero-config local dev; set false in prod).
	AuthDisabled bool
	// Environment is the deployment environment label ("development" or "production").
	Environment string
	// ZombieWindow is the inactivity threshold after which an operation with zero observed calls is flagged as zombie.
	ZombieWindow time.Duration
	// AllowZeroTrafficAutoPass downgrades breaking changes on operations with zero observed traffic and zero declared consumers.
	AllowZeroTrafficAutoPass bool
	// WebhookSecret is the default HMAC-SHA256 signing secret for outbound webhooks.
	WebhookSecret string
	// WebhookAllowedDomains restricts outbound webhook hosts when non-empty.
	WebhookAllowedDomains []string
	// AllowPrivateWebhooks permits webhooks to private/loopback IPs (for local dev/testing only).
	AllowPrivateWebhooks bool
	// CORSAllowedOrigins is the comma-separated list of allowed CORS origins.
	CORSAllowedOrigins []string
}

// LoadFromEnv loads Config from environment variables with sensible defaults.
func LoadFromEnv() Config {
	cfg := Config{
		HTTPAddr:                 envOr("TESSERA_HTTP_ADDR", ":9440"),
		OTLPGRPCAddr:             envOr("TESSERA_OTLP_GRPC_ADDR", ":4317"),
		DatabaseURL:              envOr("DATABASE_URL", "sqlite://./tessera.db"),
		AuthDisabled:             envBool("AUTH_DISABLED", true),
		Environment:              envOr("ENVIRONMENT", "development"),
		ZombieWindow:             time.Duration(envInt("TESSERA_ZOMBIE_DAYS", 30)) * 24 * time.Hour,
		AllowZeroTrafficAutoPass: envBool("TESSERA_ZERO_TRAFFIC_AUTOPASS", false),
		WebhookSecret:            os.Getenv("WEBHOOK_SECRET"),
		WebhookAllowedDomains:    envCSV("WEBHOOK_ALLOWED_DOMAINS"),
		AllowPrivateWebhooks:     envBool("TESSERA_ALLOW_PRIVATE_WEBHOOKS", false),
		CORSAllowedOrigins:       envCSV("CORS_ALLOWED_ORIGINS"),
	}
	if len(cfg.CORSAllowedOrigins) == 0 {
		cfg.CORSAllowedOrigins = []string{"*"}
	}
	return cfg
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envCSV(key string) []string {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
