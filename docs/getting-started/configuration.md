# Configuration

Tessera v2 is configured via environment variables and CLI flags. CLI flags on `tessera serve`, `tessera check`, `tessera publish`, `tessera map`, and `tessera mcp` override the corresponding environment variables.

## Server Environment Variables

| Variable | Description | Default |
|---|---|---|
| `TESSERA_HTTP_ADDR` | HTTP listen address for the REST v1 API, embedded Web UI, OTLP/HTTP (`/v1/traces`), MCP (`/mcp`), `/docs`, and `/openapi.yaml`. | `:9440` |
| `TESSERA_OTLP_GRPC_ADDR` | Embedded OTLP/gRPC trace receiver address. Set to `off` to disable gRPC ingestion and use HTTP `/v1/traces` only. An empty environment value uses the default. | `:4317` |
| `DATABASE_URL` | Database connection URI. Supports embedded SQLite (`sqlite://./tessera.db`, `sqlite://:memory:`) or PostgreSQL (`postgres://user:pass@host:5432/tessera?sslmode=disable`). | `sqlite://./tessera.db` |
| `AUTH_DISABLED` | When `true`, `/api/*` endpoints accept unauthenticated requests (ideal for local dev). Set to `false` in production to enforce API keys and scopes. | `true` |
| `ENVIRONMENT` | Deployment environment label (`development` or `production`). | `development` |
| `TESSERA_ZOMBIE_DAYS` | Number of days with zero observed OTLP traffic before a contracted operation is flagged as `zombie_operation` in drift reports. | `30` |
| `TESSERA_ZERO_TRAFFIC_AUTOPASS` | When enabled, allow breaking changes on a service without consumer evidence only if it has no observed calls. With the default setting a breaking change on such a service requires review. | `false` |
| `WEBHOOK_SECRET` | Default HMAC-SHA256 signing secret used to sign outbound webhooks (`X-Tessera-Signature: sha256=...`) when a webhook record does not define its own secret. | *(empty)* |
| `WEBHOOK_ALLOWED_DOMAINS` | Comma-separated allowlist of permitted outbound webhook hostnames/suffixes (e.g., `hooks.slack.com,internal.example.com`). Empty permits all public hosts. | *(all public)* |
| `TESSERA_ALLOW_PRIVATE_WEBHOOKS` | Permit outbound webhooks to loopback or RFC 1918 private IPs. Keep `false` in production for SSRF protection. | `false` |
| `CORS_ALLOWED_ORIGINS` | Comma-separated allowed CORS origins for browser clients (matched against the request `Origin` header). | `*` |
| `TESSERA_SCAN` | Comma-separated local paths or Git URLs to scan and import on server startup (overridden by `--scan`). Set at most one startup import option. | *(empty)* |
| `TESSERA_WORKSPACE` | Path to a `tessera-workspace.yaml` manifest to scan and import on startup (overridden by `--workspace`). | *(empty)* |
| `TESSERA_SEED_DEMO` | Seed the sample microservice topology and pending ChangeSet into an empty database on startup (overridden by `--seed-demo`). | `false` |

## CLI Environment Variables

Client commands (`tessera check`, `tessera publish`, `tessera changeset`, `tessera dependency`, `tessera release`, `tessera map`, `tessera review --server`, `tessera mcp --server`) also read:

| Variable | Description | Default |
|---|---|---|
| `TESSERA_URL` | Base URL of the Tessera server (overridden by `--server`). | `http://localhost:9440` |
| `TESSERA_API_KEY` | API key sent in the `X-API-Key` header (overridden by `--api-key`). | *(empty)* |
| `TESSERA_SLACK_<DESTINATION>` | Incoming Slack webhook URL (`https://hooks.slack.com/services/...`) used by `tessera watch --notify` for a matching uppercased destination name (e.g., `TESSERA_SLACK_BOOK_TEAM` for `book-team`). | *(empty)* |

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

When `AUTH_DISABLED=false`, every request under `/api/` and every HTTP MCP request requires an API key passed via either header:

- `X-API-Key: tsr_...`
- `Authorization: Bearer tsr_...`

The embedded UI prompts for your key when the API requires one. Use HTTPS or a trusted loopback instance. Tessera keeps the key in memory for the current page and preserves the URL of the review you opened. Signing out or reloading clears the key. Set `TESSERA_API_KEY` for CLI requests.

Before enabling authentication on a new database, create a team and an admin key on a trusted loopback instance using that same database. Save the token when issued. Restart the instance with `AUTH_DISABLED=false`.

| Scope | Allowed Operations |
|---|---|
| `read` | HTTP MCP and `GET` endpoints under `/api/` (`GET /api/v1/api-keys` is scoped to your own team unless you hold `admin`). |
| `write` | Read, check and diff. Manage your team's services, interfaces, settings and webhooks. Publish, rebase, refresh or withdraw for your producers. Create, edit or delete declarations and respond to reviews for your consumers. |
| `admin` | Manage teams, keys, service ownership, global hooks, repositories, discovery and simulated evidence. Manage any producer. Override publication with a recorded reason. Consumer declarations and responses still require a key for the consumer's team. |

### Assign separate producer and consumer keys

Give each independently managed service a team. Use separate write keys for producer CI and each consumer's review process. A single team that owns both ends can still act on both sides. Assign unowned services before asking for an authenticated response. To migrate an existing installation, move repository sync and global discovery to an administrator credential and replace shared approval keys with team keys. A transfer between producer teams requires refreshing pending reviews.

Authenticated requests use `api-key/<id>` for the actor. A client-supplied `actor` or `actor_type` cannot change that attribution. The audit event includes `authenticated_by` with key ID, team ID, admin scope and whether the credential is registered for an agent. A credential identifies a delegate. It cannot establish the identity of a person using it. Key creation, revocation and service ownership changes have their own audit events. Historical events and events from local auth-disabled sessions lack this authentication evidence.

An administrator can issue credentials, configure trusted repository imports and transfer ownership. Treat that administrator, the database operator and configured repository sources as trusted. Reads span teams. These controls govern changes inside one Tessera installation. They do not isolate tenants, independently authenticate code in a manifest, or prevent a deployment that bypasses Tessera.

Health checks, `/v1/traces`, the gRPC collector, docs and the embedded UI remain accessible without an API key. Protect collectors with network policy. A reported trace is evidence of activity and cannot grant consent. HTTP MCP requires read scope when authentication is enabled.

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

## `tessera-workspace.yaml` Multi-Repo Workspace

Use an explicit `tessera-workspace.yaml` manifest with `--workspace <file>` on `tessera scan`, `tessera explore`, and `tessera mcp` to combine sibling repositories and standalone API specs without repeating paths on the command line:

```yaml
version: 1
name: Bookshop Workspace
inputs:
  - path: ./storefront
  - path: ../team-a/api
    name: team-a-api
  - path: ../team-b/api
    name: team-b-api
  - path: ../specs/openapi.yaml
    name: catalog
```

- Paths must be relative to the `tessera-workspace.yaml` file (absolute paths, URLs, and symlinked config files are rejected).
- Optional `name:` overrides the virtual mount prefix, letting colliding directory basenames (`api`) or generic standalone specs (`openapi.yaml`) coexist cleanly.
- Workspaces support 1 to 64 inputs and are strictly opt-in via `--workspace`.
