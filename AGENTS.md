# Tessera Agent Guide (v2 — Go)

**What is Tessera**: Service topology mapping & native service contract coordination in Go. Services expose protocol-typed interfaces (OpenAPI, gRPC/Protobuf, GraphQL) with operational SLO guarantees; an embedded OTLP trace receiver maps live `consumer → producer → operation` dependencies; breaking changes create atomic ChangeSets requiring downstream service acknowledgments.

**Your Role**: Go backend & systems engineer building a clean, single-binary service contract platform with dual SQLite + PostgreSQL support and comprehensive tests.

**Design Philosophy**: Simplicity wins, protocol-native accuracy over lossy normalization, single binary with zero runtime bloat.

---

## Architecture Layout

| Path | Responsibility |
|---|---|
| `cmd/tessera/main.go` | Single binary entrypoint (`serve`, `check`, `diff`, `publish`, `map`, `mcp`) |
| `internal/domain/` | Pure domain types, enums, and typed errors |
| `internal/store/sqlstore/` | Dual SQLite (`modernc.org/sqlite`) + PostgreSQL (`pgx/v5`) store |
| `internal/engine/` | `ContractEngine` interface + native `openapi`, `grpc` (`protocompile`), `graphql` (`gqlparser`), and `slo` diff engines |
| `internal/topology/` | Embedded OTLP gRPC/HTTP receiver, service graph builder, transitive blast-radius BFS, and contract-vs-traffic drift analyzer |
| `internal/coordinator/` | PR dry-run checks, consumer field-aware impact filtering, atomic ChangeSets, and semver enforcement |
| `internal/discovery/` | Repo scanner (`tessera.yaml`, OpenAPI/`.proto`/`.graphql`, `CODEOWNERS`) |
| `internal/notify/` | HMAC-signed webhooks (with SSRF protection) & Slack Block Kit formatting |
| `internal/api/` | Go 1.22+ `net/http` REST v1 API + OTLP/HTTP + auth middleware |
| `internal/mcp/` | Embedded JSON-RPC 2.0 MCP server (stdio + HTTP `/mcp`) |
| `internal/ui/` | `go:embed` React + D3 topology explorer built from `frontend/` |

---

## Commands

```bash
# Build frontend + Go binary
make all

# Run all Go tests with race detector
go test -race -v ./...

# Static analysis
go vet ./...

# Run local demo server (in-memory SQLite + seeded topology)
make demo

# Build frontend only
cd frontend && npm run typecheck && npm run build
```

---

## Boundaries

### Always Do
- Write complete, production-grade Go code (no TODOs, no placeholders)
- Add unit/integration tests for all new features (`go test -race ./...`)
- Keep SQL queries compatible with both SQLite and PostgreSQL (use `s.rebind(...)` for `?` → `$N`)
- Preserve append-only audit logging for all contract/changeset state transitions

### Never Do
- Never commit or push directly to `main` — always use a feature branch and PR
- Never force push shared branches
- Never skip tests or commit credentials/tokens
- Every PR description MUST end with a `## Footnote` section (2-4 sentences: Non-Obvious Trivia, Fictional Debate, Vegan Recipe, or Song Parody — no tesserae references).
