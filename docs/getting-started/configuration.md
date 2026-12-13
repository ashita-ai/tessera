# Configuration

Tessera v2 is configured via environment variables and CLI flags. CLI flags on `tessera serve`, `tessera check`, `tessera publish`, `tessera map`, and `tessera mcp` override the corresponding environment variables.

## Server Environment Variables

| Variable | Description | Default |
|---|---|---|
| `TESSERA_HTTP_ADDR` | HTTP listen address for the REST v1 API, embedded Web UI, OTLP/HTTP (`/v1/traces`), MCP (`/mcp`), `/docs`, and `/openapi.yaml`. | `:9440` |
| `TESSERA_OTLP_GRPC_ADDR` | Embedded OTLP/gRPC trace receiver address. Set to `off` or empty to disable gRPC ingestion and use HTTP `/v1/traces` only. | `:4317` |
| `DATABASE_URL` | Database connection URI. Supports embedded SQLite (`sqlite://./tessera.db`, `sqlite://:memory:`) or PostgreSQL (`postgres://user:pass@host:5432/tessera?sslmode=disable`). | `sqlite://./tessera.db` |
| `AUTH_DISABLED` | When `true`, `/api/*` endpoints accept unauthenticated requests (ideal for local dev). Set to `false` in production to enforce API keys and scopes. | `true` |
| `ENVIRONMENT` | Deployment environment label (`development` or `production`). | `development` |
| `TESSERA_ZOMBIE_DAYS` | Number of days with zero observed OTLP traffic before a contracted operation is flagged as `zombie_operation` in drift reports. | `30` |
| `TESSERA_ZERO_TRAFFIC_AUTOPASS` | When `true`, downgrades breaking changes on operations with zero observed traffic and zero active blocking consumers so they do not block CI. | `false` |
| `WEBHOOK_SECRET` | Default HMAC-SHA256 signing secret used to sign outbound webhooks (`X-Tessera-Signature: sha256=...`) when a webhook record does not define its own secret. | *(empty)* |
| `WEBHOOK_ALLOWED_DOMAINS` | Comma-separated allowlist of permitted outbound webhook hostnames/suffixes (e.g., `hooks.slack.com,internal.example.com`). Empty permits all public hosts. | *(all public)* |
| `TESSERA_ALLOW_PRIVATE_WEBHOOKS` | Permit outbound webhooks to loopback or RFC 1918 private IPs. Keep `false` in production for SSRF protection. | `false` |
| `CORS_ALLOWED_ORIGINS` | Comma-separated allowed CORS origins for browser clients. | `*` |

## CLI Environment Variables

Client commands (`tessera check`, `tessera publish`, `tessera map`) also read:

| Variable | Description | Default |
|---|---|---|
| `TESSERA_URL` | Base URL of the Tessera server (overridden by `--server`). | `http://localhost:9440` |
| `TESSERA_API_KEY` | API key sent in the `X-API-Key` header (overridden by `--api-key`). | *(empty)* |

## Database Selection

Tessera uses a single unified `sqlstore` layer that automatically runs idempotent schema migrations on startup for both dialects:

=== "SQLite (Zero-Dependency Local / Edge)"

    ```bash
    # Persistent local file (WAL mode enabled automatically)
    tessera serve --db sqlite://./tessera.db

    # Ephemeral in-memory database (great for demos & tests)
    tessera serve --db sqlite://:memory: --seed-demo
    ```

=== "PostgreSQL (Production / Multi-Replica)"

    ```bash
    export DATABASE_URL="postgres://tessera:secret@db.internal:5432/tessera?sslmode=require"
    export AUTH_DISABLED="false"
    export ENVIRONMENT="production"
    tessera serve --addr :9440 --otlp-grpc :4317
    ```

## Authentication & API Key Scopes

When `AUTH_DISABLED=false`, every request under `/api/` requires an API key passed via either header:

- `X-API-Key: tsr_...`
- `Authorization: Bearer tsr_...`

Scopes map cleanly to HTTP methods:

| Scope | Allowed Operations |
|---|---|
| `read` | All `GET` endpoints (topology, contracts, blast radius, drift, changesets, audit) |
| `write` | All `read` endpoints plus `POST`, `PATCH`, and `PUT` (checks, publishes, acknowledgments, repo sync, dependencies) |
| `admin` | Full access including `DELETE` endpoints (service deletion, API key revocation, webhook deletion) and `force-publish` |

Note that non-`/api/` endpoints (`/healthz`, `/v1/traces`, `/docs`, `/openapi.yaml`, and the embedded UI) remain accessible without `/api/` key enforcement so collectors and health probes work cleanly; place Tessera behind your internal ingress/network policy when exposing `/v1/traces` or `/mcp`.

## Webhook Security (SSRF & HMAC)

Outbound webhooks are protected by default:

1. **SSRF protection** — Hostnames are resolved via DNS and any loopback, link-local, unspecified, or private RFC 1918 IP is rejected unless `TESSERA_ALLOW_PRIVATE_WEBHOOKS=true`.
2. **Domain allowlisting** — Set `WEBHOOK_ALLOWED_DOMAINS=hooks.slack.com,api.pagerduty.com` to restrict egress to approved destinations.
3. **HMAC-SHA256 signatures** — Non-Slack webhooks include `X-Tessera-Event` and `X-Tessera-Signature: sha256=<hex-hmac>` computed over the raw JSON request body. Deliveries automatically retry up to 3 times with quadratic backoff.

## `tessera.yaml` Service Manifest

Place an optional `tessera.yaml` at the root of each service repository to declaratively bind specs, compatibility modes, operational SLO guarantees, and explicit dependencies:

```yaml
service: orders-api
team: commerce
environment: production
tier: critical                 # critical | standard | internal
otel_service_name: orders-api  # matches OTel resource attribute service.name

interfaces:
  - name: orders-http
    protocol: openapi
    spec: api/openapi.yaml
    compatibility_mode: backward # backward | forward | full | none
    guarantees:
      latency_p99_ms: 120
      latency_p95_ms: 80
      availability_pct: 99.95
      rate_limit_rps: 2000
      auth_scheme: bearer
      idempotent: true
      deprecation_days: 90
      max_error_rate_pct: 0.5

  - name: orders-grpc
    protocol: grpc
    spec: proto/orders.proto
    compatibility_mode: backward

dependencies:
  - service: billing-svc
    operations:
      - "POST /charges"
    used_fields:
      - charge_id
      - status
```
