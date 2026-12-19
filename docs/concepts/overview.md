# Architecture Overview

Tessera ships as a **single static Go binary** (`CGO_ENABLED=0`) embedding a React + D3 web UI, protocol-native contract engines, an MCP server, and an optional OpenTelemetry receiver. It supports two progressive operating modes:

```mermaid
flowchart LR
  subgraph LOCAL["Local / Offline Mode (Zero Server)"]
    GIT["Git Repo / Workspace"] --> DISC["Static Discovery<br/>(Routes, Specs, Callers, SQL, Queues)"]
    DISC --> LR["Local Review & Impact<br/>(CLI · Explore UI · Local MCP)"]
  end

  subgraph SHARED["Shared Registry Mode (tessera serve)"]
    REPOS["Git Repo Sync & K8s"] --> STORE["SQLite / PostgreSQL"]
    OTLP["OTLP gRPC :4317<br/>OTLP HTTP /v1/traces"] --> STORE
    STORE --> COORD["Coordinator & Drift<br/>(ChangeSets · Signed Checks · Gates)"]
    COORD --> INTERFACES["REST v1 · Embedded UI · Server MCP · Webhooks"]
  end

  LR -. "Optional read-only<br/>--server enrichment" .-> SHARED
```

1. **Local / Offline Mode** — Indexes code, manifests, and contracts directly from disk or Git without a database or running application. Powers `tessera preflight`, `explore`, `review`, `repair`, `watch`, `scan`, `diff`, and stdio local MCP.
2. **Shared Registry Mode** — Persists published contracts, consumer `used_fields` declarations, release conditions, and live OpenTelemetry observations in SQLite or PostgreSQL. Coordinates cross-repo breaking changes via atomic [ChangeSets](changesets.md) and [cryptographic deployment gates](../guides/release-gates.md).

---

## Shared Registry Domain Model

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
| **Team** | Owns services; holds Slack webhook config and scopes API keys. |
| **Service** | Deployable unit (`orders-api`, `billing-svc`) with `environment`, `tier` (`critical`, `standard`, `internal`), `repo_url`, and `otel_service_name`. |
| **ServiceInterface** | One protocol-typed surface on a service (`openapi`, `grpc`, `graphql`) with its own `compatibility_mode` and `semver_mode`. |
| **Contract** | Immutable published revision containing `raw_spec`, `spec_hash`, extracted `operations`, and optional operational `guarantees` (SLOs). |
| **ServiceDependency** | Directed `consumer -> producer -> operation` edge (`*` or exact key like `GET /orders/{id}`) carrying `source` (`declared`, `otlp`, `static`), optional `used_fields`, optional release conditions, and live call/latency stats. |
| **ObservedOperation** | Server-side per-operation traffic counters (`call_count`, `error_count`, `p50/p95/p99`) aggregated from OTLP `SERVER` spans. |
| **ChangeSet** | Atomic proposal spanning all modified interfaces of a service in one submission, listing affected consumers, migration steps, and coverage gaps. |
| **Acknowledgment** | Consumer response (`approved`, `ready`, `migrating`, `blocked`) with optional migration deadline, notes, and signed Ed25519 attestations. |
| **AuditEvent & Receipt** | Append-only record and hashed publication/proposal snapshot committed in the same database transaction as every state transition. |

---

## Single-Binary Package Layout

| Package | Responsibility |
|---|---|
| `cmd/tessera`, `internal/cli` | CLI entrypoint, Cobra commands, server wiring, and `tessera demo` seeding |
| `internal/localreview` | Local Git review, history, impact tracing, repair planning, watches, and Explore sessions |
| `internal/discovery` | Static code/manifest/spec scanner (HTTP, gRPC, GraphQL, Docker, K8s, queues, SDKs) and Git repo sync |
| `internal/wire`, `internal/wireuse`, `internal/sqluse` | Go JSON struct compatibility checks, handler/decoder tracing, and SQL migration/query analysis |
| `internal/engine` | Protocol-native diff engines: `openapi`, `grpc` (`protocompile`), `graphql` (`gqlparser`), and `slo` |
| `internal/topology` | Embedded OTLP gRPC/HTTP receiver, `GraphBuilder` (service map + BFS blast radius), and `DriftAnalyzer` |
| `internal/coordinator` | Dry-run `Check`, `used_fields` filtering, atomic `ChangeSet` lifecycle, rebase, and release verification |
| `internal/store/sqlstore` | Unified SQLite (`modernc.org/sqlite`) + PostgreSQL (`pgx/v5`) store with automatic migrations |
| `internal/api`, `internal/mcp`, `internal/notify` | REST v1 HTTP API, `/v1/traces`, `/docs`, `/openapi.yaml`, stdio/HTTP MCP server, and SSRF-protected webhooks |
| `internal/ui` | `go:embed` React + TypeScript + D3 web UI served at `/` |
