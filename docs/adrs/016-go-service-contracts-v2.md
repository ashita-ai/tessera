# ADR-016: Tessera v2 — Full Go Rewrite & Native Service Contract Architecture

**Status:** Accepted  
**Date:** 2026-12-13  

## Context

Tessera v1 (Python / FastAPI / SQLAlchemy) originated as a data-warehouse contract coordinator (`Team → Asset → JSON Schema Contract`). Although ADR-014 attempted an incremental pivot to services, three structural limitations remained baked into the architecture:

1. **Services were a folder wrapper, not first-class topology nodes.** Dependencies lived in an asset-to-asset table (`AssetDependencyDB`) and registrations were team-scoped rather than service- or operation-scoped.
2. **Lossy JSON Schema flattening broke real service contracts.** OpenAPI endpoints collapsed request + response into a single JSON Schema (losing request contravariance vs. response covariance), and `.proto` parsing used regex that dropped protobuf wire field numbers and collapsed distinct wire encodings (`int64` vs. `sint64`).
3. **Post-merge repo polling & Jaeger polling introduced lag and alert fatigue.** Breaking changes were detected after merge, created one proposal per endpoint instead of one atomic PR ChangeSet, and couldn't filter out unaffected consumers.

## Decision

Rewrite Tessera in place in **Go** as a single static binary (`cmd/tessera`) with:

- **First-class Service Graph data model** (`Service → ServiceInterface → Contract (Operations + SLO Guarantees)` and `ServiceDependency (Consumer → Producer → Operation + UsedFields + live OTLP stats)`).
- **Protocol-native `ContractEngine` plugins** using Go's native ecosystem:
  - OpenAPI 3.0/3.1 with true contravariant request + covariant response + auth diffing
  - Protobuf/gRPC compiled via `bufbuild/protocompile` for genuine wire-tag and wire-encoding checks
  - GraphQL SDL AST diffing via `vektah/gqlparser/v2`
  - Service SLO / behavioral guarantee diffing (`latency_p99_ms`, `availability_pct`, `rate_limit_rps`, `auth_scheme`, `idempotent`)
- **Embedded OTLP gRPC (`:4317`) & HTTP (`/v1/traces`) trace receiver** that maps live `service → service → operation` edges and drives automated **Drift & Shadow API** detection (shadow endpoints, zombie operations, undeclared consumers, stale dependencies, SLO breaches).
- **Atomic PR-native ChangeSets** with consumer field-level impact filtering (`tessera check` in CI, per-service acknowledgments, auto-publish on full sign-off).
- **Dual SQLite + PostgreSQL storage** (`modernc.org/sqlite` + `pgx/v5`) and **embedded React + D3 UI** (`go:embed`) + **built-in MCP server** (stdio & HTTP).

## Consequences

- Zero-dependency local startup (`tessera serve --seed-demo`) and ~25MB container images.
- Accurate wire- and protocol-level breaking change detection across HTTP, gRPC, and GraphQL.
- Clean plugin boundary (`engine.ContractEngine`) to re-introduce AsyncAPI and data warehouse contracts as first-class interface protocols without distorting service semantics.
