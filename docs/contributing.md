# Contributing to Tessera v2

Contributions are welcome! Tessera v2 is a Go + React/TypeScript monorepo that compiles into a single static binary.

## Prerequisites

- **Go 1.26+**
- **Node.js 22+ & npm** (for the embedded React + D3 UI in `frontend/`)
- **Docker** (optional, for PostgreSQL integration testing or container builds)

## Repository Layout

| Path | Responsibility |
|---|---|
| `cmd/tessera/main.go` | Single binary CLI entrypoint |
| `internal/cli/` | Cobra subcommands (`serve`, `diff`, `check`, `publish`, `map`, `mcp`) & demo seeder |
| `internal/domain/` | Pure domain types, enums, and typed errors |
| `internal/store/sqlstore/` | Dual SQLite (`modernc.org/sqlite`) + PostgreSQL (`pgx/v5`) store & migrations |
| `internal/engine/` | `ContractEngine` interface + native `openapi`, `grpc`, `graphql`, and `slo` diff engines |
| `internal/topology/` | OTLP gRPC/HTTP receiver, service graph builder, BFS blast radius, drift analyzer |
| `internal/coordinator/` | PR dry-run checks, consumer `used_fields` filtering, atomic ChangeSets, semver |
| `internal/discovery/` | Repo scanner (`tessera.yaml`, Docker Compose, K8s, specs, `CODEOWNERS`) |
| `internal/notify/` | SSRF-protected HMAC-SHA256 webhooks & Slack Block Kit formatter |
| `internal/api/` | Go 1.22+ `net/http` REST v1 API, OTLP/HTTP, `/docs`, `/openapi.yaml`, auth middleware |
| `internal/mcp/` | Embedded JSON-RPC 2.0 MCP server (stdio + `POST /mcp`) |
| `internal/ui/` | `go:embed` static SPA bundle built from `frontend/` |
| `frontend/` | React + TypeScript + D3 service topology & contract explorer |

## Development Commands

```bash
# Build frontend + Go binary (./bin/tessera)
make all

# Run all Go tests with the race detector
go test -race -v ./...

# Static analysis
go vet ./...

# Launch local demo server (in-memory SQLite + seeded topology on :9440)
make demo

# Frontend typecheck & production build
cd frontend && npm ci && npm run typecheck && npm run build
```

## Coding Guidelines

1. **Dual SQLite + PostgreSQL compatibility** — Every query in `internal/store/sqlstore/` must work identically on both SQLite and PostgreSQL. Always use `s.rebind(...)` to translate `?` placeholders to `$N` for PostgreSQL.
2. **Protocol-native accuracy** — Never introduce lossy schema flattening. New protocols should implement `engine.ContractEngine` with native parsing and variance-aware diffing.
3. **Append-only audit trail** — Preserve immutable `AuditEvent` logging for all contract publishing, ChangeSet creation, acknowledgment, withdrawal, and force-publish transitions.
4. **Tests required** — Add unit and integration tests for all new features and bug fixes, and verify `go test -race ./...` and `go vet ./...` pass cleanly before opening a PR.

## Submitting a Pull Request

1. Create a feature branch from `main` (never commit directly to `main`).
2. Keep commits focused and descriptive.
3. Verify:
   ```bash
   go vet ./...
   go test -race ./...
   cd frontend && npm run typecheck && npm run build
   ```
4. Open a pull request describing the change, motivation, and test coverage.
