# Contributing to Tessera

Contributions are welcome! Tessera is a Go + React/TypeScript monorepo that compiles into a single static binary.

## Prerequisites

- **Go** matching the version in `go.mod` (`1.26.12`)
- **Node.js 22+ and npm** (for the embedded React + D3 UI in `frontend/`)
- **Docker** or local PostgreSQL (optional, for PostgreSQL integration testing or container builds)

---

## Repository Layout

| Path | Responsibility |
|---|---|
| `cmd/tessera/main.go` | Single binary CLI entrypoint |
| `internal/cli/` | Cobra commands, terminal formatting, remote client, server wiring, and demo seeding |
| `internal/localreview/` | Local Git review, history, impact, context, repair, watches, and Explore sessions |
| `internal/discovery/` | Static repo/code/manifest/spec scanner and Git repository sync |
| `internal/wire/`, `internal/wireuse/`, `internal/sqluse/` | Go JSON compatibility checks, handler/decoder tracing, and SQL migration analysis |
| `internal/domain/` | Pure domain types, enums, and typed errors |
| `internal/store/sqlstore/` | Dual SQLite (`modernc.org/sqlite`) + PostgreSQL (`pgx/v5`) store & migrations |
| `internal/engine/` | `ContractEngine` interface + native `openapi`, `grpc`, `graphql`, and `slo` engines |
| `internal/topology/` | OTLP gRPC/HTTP receiver, service graph builder, BFS blast radius, and drift analyzer |
| `internal/coordinator/` | PR dry-run checks, consumer `used_fields` filtering, atomic ChangeSets, rebase, and release checks |
| `internal/notify/` | SSRF-protected HMAC-SHA256 webhooks & Slack Block Kit formatter |
| `internal/api/` | Go `net/http` REST v1 API, `/v1/traces`, `/docs`, embedded `/openapi.yaml`, auth middleware |
| `internal/mcp/` | Embedded JSON-RPC 2.0 MCP server (stdio + `POST /mcp`) |
| `internal/ui/` | `go:embed` static SPA bundle built from `frontend/` (`internal/ui/dist/` is gitignored) |
| `frontend/` | React + TypeScript + D3 web UI, unit tests (`tests/`), and Playwright checks (`browser/`) |

---

## Build & Run Locally

From the repository root, run `make all` once to build the embedded UI and Go binary. After `internal/ui/dist/` exists, `make build` recompiles Go quickly without rebuilding the frontend.

```sh
make all
./bin/tessera demo --addr 127.0.0.1:0
```

When adding or editing HTTP routes in `internal/api/`, update `internal/api/openapi.yaml` and run:

```sh
go test ./internal/api -run TestServedOpenAPIMatchesServerRoutes
```

---

## Standard Verification Checks

Run these checks before opening a pull request:

```sh
# Go vet + race test suite (SQLite by default)
go vet ./...
go test -race -count=1 ./...

# Also exercise PostgreSQL against a disposable database
TESSERA_TEST_POSTGRES="postgres://user:pass@localhost:5432/tessera_test?sslmode=disable" \
  go test -race -count=1 ./internal/store/sqlstore ./internal/coordinator ./internal/api

# Frontend lint, typecheck, unit tests, and production bundle
(cd frontend && npm ci && npm run lint && npm run typecheck && npm test && npm run build)
make build

# Documentation strict build (Python 3.11 + pinned MkDocs Material)
python -m pip install mkdocs==1.6.1 mkdocs-material==9.8.2
mkdocs build --strict
```

Do not commit generated bundles under `internal/ui/dist/`. Verify UI changes at both desktop and phone widths.

---

## Coding Guidelines

1. **Dual SQLite + PostgreSQL parity** — Every query in `internal/store/sqlstore/` must behave identically on both dialects. Always use `s.rebind(...)` for positional parameters.
2. **Protocol-native accuracy** — Never flatten protocols into lossy JSON Schema. New protocols should implement `engine.ContractEngine`.
3. **Append-only audit trail** — Commit contract/ChangeSet transitions atomically alongside their `AuditEvent` and receipt records.
4. **Documentation hygiene** — Keep user-facing guides (`README.md`, `quickstart.md`, `mcp-agents.md`, `ci-cd.md`) crisp and human-readable. Put new CLI flags in `docs/reference/cli.md`, new MCP tool fields in `docs/reference/mcp-tools.md`, and scanner heuristics or byte/file caps in `docs/reference/analysis-limits.md`.

---

## End-to-End Demo Drivers & Verification Scripts

Run `make build` first for all checks except `--http` / `--otlp` / `--example`. Each Node driver accepts `--help`.

| Check | Command | What It Verifies |
|---|---|---|
| **Bookshop E2E** | `bash scripts/check-bookshop.sh` | Temporary `make install`, CLI/MCP trace, breaking review, control watch, and clean restore |
| **Interactive bookshop HTML** | `node scripts/bookshop-demo.mjs --check` | 7 scenarios, 9 client/server pairs, rollback, freeze gates, and embedded JSON in `docs/bookshop.html` (`--write` to refresh) |
| **Release walkthrough HTML** | `node scripts/release-demo.mjs --check` | 4 decoder pairs, OTLP trace, independent signed approval, deployment checks, and `docs/release.html` (`--traces`, `--otlp`, `--browser`, `--write`) |
| **Missing orders HTML** | `node scripts/last-page.mjs --check` | 8 paginated exports, withdrawal, 5 deployment trials, offline verification, and `docs/last-page.html` (`--http`, `--brief`, `--evidence`, `--write`) |
| **Strict Go readers** | `bash scripts/shipping-demo.sh` | `JSON_STRICT_ADDITION`, `--fail-on-wire`, and 16 loopback HTTP responses |
| **SQL migrations** | `node --experimental-sqlite scripts/migration-demo.mjs` | Staged migration + late writes on SQLite (add `--postgres` for a disposable Postgres cluster) |
| **Frontend API client map** | `make test-client` | Compares all `frontend/src/lib/api.ts` calls against static `tessera scan` + 5 React field reads |
| **Offline browser checks** | `node frontend/browser/{bookshop,release,last-page}.mjs` | Chrome checks at desktop and phone widths (320px–1440px) with zero network requests |
| **Route behavior benchmark** | `make test-route-behavior` | 400 synthetic Go `net/http` routes verified via loopback HTTP vs. local MCP review |
| **Pinned public repos** | `make test-projects` | Determinism and accuracy across 11 pinned OSS repos (needs Git, jq, Helm; set `TESSERA_SAMPLES_DIR` for offline runs) |
| **Public MCP replays** | `make test-agent-projects` | Real MCP sessions across 7+ pinned OSS repos (supports `--plans`, `--traffic`, `--queues`, `--sql`; set `TESSERA_AGENT_SAMPLES_DIR` offline) |
| **Airflow reader release** | `node scripts/check-agent-release.mjs` | 20 loopback requests across two Airflow revisions, consumer policies, and signed approvals (`--readers` for decoder check only) |

---

## Benchmarks & Fuzz Tests

```sh
# Discovery throughput (set TESSERA_BENCH_REPO=/path/to/repo to benchmark a real checkout)
go test -run '^$' -bench '^BenchmarkAutoDetect$' -benchmem ./internal/discovery

# Workspace impact & preflight batching
go test -run '^$' -bench '^BenchmarkWorkspace(Impact|Preflight)$' -benchmem -count=5 ./internal/localreview

# Service graph (650 services) & drift scaling (150 vs 1,500 services)
go test -run '^$' -bench '^Benchmark(BuildServiceGraph|Drift)$' -benchmem -count=5 ./internal/topology

# Fuzz targets (run one at a time)
go test -run '^$' -fuzz '^FuzzClientEvidence$' -fuzztime 10m ./internal/discovery
go test -run '^$' -fuzz '^FuzzAlternativeOrder$' -fuzztime 10m ./internal/engine/openapi
go test -run '^$' -fuzz '^FuzzSchemaIdentity$' -fuzztime 10m ./internal/engine/openapi
```

---

## How Tessera Releases Ship

1. **Pull requests** run frontend checks + browser demos, Go race tests against both SQLite and PostgreSQL, Docker source builds, all end-to-end demo scripts, and cross-compiled native binary smoke tests across Linux (`amd64`/`arm64`), macOS, and Windows.
2. **Docs changes on `main`** build with `mkdocs build --strict` and deploy automatically via GitHub Pages.
3. **Version tags (`v2.x.y`)** on commits already in `main` wait for all tests, container smokes, and desktop smoke checks before publishing the 6 binaries + `SHA256SUMS` to GitHub Releases and the multi-arch container image to `ghcr.io/ashita-ai/tessera`.

## Submitting a Pull Request

1. Branch from `origin/main` (never commit or push directly to `main`, never force-push shared branches).
2. Run the verification checks above and describe the behavior change, test coverage, and any upgrade steps.
3. End your PR description with a `## Footnote` section (2–4 sentences of non-obvious trivia, fictional debate, a vegan recipe, or a song parody—no references to tesserae).
