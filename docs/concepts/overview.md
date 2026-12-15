# Architecture Overview

## From a source line to a rollout

1. **Local discovery** indexes evidence from code, manifests and contracts. The CLI, browser and [local MCP tools](../guides/mcp-agents.md) use it to trace calls. A service can appear on the map without a declared contract.
2. **Local review** compares tracked files against a Git baseline. Each protocol has its own compatibility rules. Additional checks look for missing registrations and Go JSON changes.
3. **Shared coordination** uses persisted contracts, consumer declarations and observed calls. Teams can review a proposal, resolve conflicting changes and approve publication. [ChangeSets](changesets.md) keep updates to multiple interfaces of one service atomic.

The local reviewer can work offline. The optional server provides the shared state described below.

## Domain Model

```mermaid
erDiagram
  TEAM ||--o{ SERVICE : owns
  SERVICE ||--o{ SERVICE_INTERFACE : exposes
  SERVICE_INTERFACE ||--o{ CONTRACT : "versions (immutable)"
  SERVICE ||--o{ SERVICE_DEPENDENCY : "consumes / produces"
  SERVICE ||--o{ OBSERVED_OPERATION : "emits OTLP traffic"
  SERVICE ||--o{ CHANGESET : "proposes atomically"
  CHANGESET ||--o{ ACKNOWLEDGMENT : "signed off by consumer"
```

| Entity | Purpose |
|---|---|
| **Team** | Owns one or more services; holds Slack channel/webhook configuration and scopes API keys. |
| **Service** | A deployable unit (`orders-api`, `billing-svc`) with `environment`, `tier` (`critical`, `standard`, `internal`), `repo_url`, and `otel_service_name`. |
| **ServiceInterface** | One protocol-typed surface on a service (`orders-http` via `openapi`, `orders-grpc` via `grpc`, `storefront` via `graphql`), with its own `compatibility_mode` and `semver_mode`. |
| **Contract** | An immutable published revision of a `ServiceInterface` containing `raw_spec`, `spec_hash`, extracted `operations`, and optional `guarantees` (SLOs). |
| **ServiceDependency** | A directed `consumer -> producer -> operation` edge (`*` for service-wide or exact key like `GET /orders/{id}`), optionally carrying `used_fields`, `source` (`declared`, `otlp`, `static`), and live latency/call stats. |
| **ObservedOperation** | Server-side per-operation traffic counters (`call_count`, `error_count`, `p50/p95/p99`) recorded from OTLP `SERVER` spans. |
| **ChangeSet** | An atomic breaking-change proposal spanning all modified interfaces of a service in one PR, listing every impacted downstream service. |
| **Acknowledgment** | A downstream consumer service's response (`approved`, `migrating`, `blocked`) with optional migration deadline and notes. |
| **AuditEvent** | An append-only record of every contract publish, ChangeSet creation, acknowledgment, withdrawal, and force-publish. |

## Single Binary Components

| Package | Responsibility |
|---|---|
| `cmd/tessera` / `internal/cli` | CLI entry point, checkout scanning, local review, watches, server and MCP commands |
| `internal/engine` | `ContractEngine` plugin interface + `openapi`, `grpc` (`protocompile`), `graphql` (`gqlparser`), and `slo` diff engines |
| `internal/topology` | Embedded OTLP gRPC/HTTP receiver, `GraphBuilder` (service map + transitive BFS blast radius), and `DriftAnalyzer` |
| `internal/coordinator` | Dry-run `Check`, field-aware impact filtering, atomic `ChangeSet` lifecycle, and semver computation |
| `internal/discovery` | Local & Git repo scanner (`tessera.yaml`, Docker Compose, K8s manifests, API specs, `CODEOWNERS`) |
| `internal/notify` | SSRF-protected HMAC-SHA256 webhooks and Slack Block Kit delivery |
| `internal/api` | Go 1.22+ `net/http` REST v1 API, `/v1/traces`, `/docs`, `/openapi.yaml`, and API key middleware |
| `internal/mcp` | Embedded JSON-RPC 2.0 MCP server (stdio and `POST /mcp`) |
| `internal/store/sqlstore` | Dual SQLite (`modernc.org/sqlite`) + PostgreSQL (`pgx/v5`) persistence with automatic migrations |
| `internal/ui` | `go:embed` React + D3 topology explorer served at `/` |
