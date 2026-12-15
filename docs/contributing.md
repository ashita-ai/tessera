# Contributing to Tessera v2

Contributions are welcome! Tessera v2 is a Go + React/TypeScript monorepo that compiles into a single static binary.

## Prerequisites

- **Go** matching the toolchain in `go.mod`
- **Node.js 22.6+ and npm** (for the embedded React + D3 UI in `frontend/`)
- **Docker** (optional, for PostgreSQL integration testing or container builds)

## Repository Layout

| Path | Responsibility |
|---|---|
| `cmd/tessera/main.go` | Single binary CLI entrypoint |
| `internal/cli/` | Cobra commands, local exploration, Git review and demo seeding |
| `internal/domain/` | Pure domain types, enums, and typed errors |
| `internal/store/sqlstore/` | Dual SQLite (`modernc.org/sqlite`) + PostgreSQL (`pgx/v5`) store & migrations |
| `internal/engine/` | `ContractEngine` interface + native `openapi`, `grpc`, `graphql`, and `slo` diff engines |
| `internal/topology/` | OTLP gRPC/HTTP receiver, service graph builder, BFS blast radius, drift analyzer |
| `internal/coordinator/` | PR dry-run checks, consumer `used_fields` filtering, atomic ChangeSets, semver |
| `internal/discovery/` | Repo scanner (`tessera.yaml`, Docker Compose, K8s, specs, `CODEOWNERS`) |
| `internal/notify/` | SSRF-protected HMAC-SHA256 webhooks & Slack Block Kit formatter |
| `internal/api/` | Go `net/http` REST v1 API, OTLP/HTTP, `/docs`, `/openapi.yaml`, auth middleware |
| `internal/mcp/` | Embedded JSON-RPC 2.0 MCP server (stdio + `POST /mcp`) |
| `internal/ui/` | `go:embed` static SPA bundle built from `frontend/` |
| `frontend/` | React + TypeScript + D3 service topology & contract explorer |

## Build and run

From the repository root, `make build` compiles the Go binary with the checked-in frontend. Use `make all` to install the pinned frontend dependencies, rebuild the UI and compile the binary. Use `make clean` to remove locally built executables. The command leaves SQLite data and the checked-in UI in place.

```sh
make build
./bin/tessera demo --addr 127.0.0.1:0
```

Follow the URL printed by the demo. The server uses in-memory SQLite and chooses a free loopback port. Stop it with Ctrl+C. To try a real project, run `./bin/tessera explore /path/to/project`.

## Run the checks

Run `bash scripts/check-bookshop.sh` to exercise the public first review with a temporary installation. It needs Go, Make, Git, Bash and jq. It checks the CLI and MCP results, the unchanged control and a clean follow-up review. The test leaves your installed copy untouched.

```sh
go vet ./...
go test -race -count=1 ./...
```

SQLite tests run locally by default. Set `TESSERA_TEST_POSTGRES` to the URL of an isolated test database to exercise both stores. The tests create tables and write fixtures. Keep credentials out of source control.

After UI changes, run the same frontend checks as CI, then rebuild the binary. Include the generated files under `internal/ui/dist/` in your commit. Check your changes through the embedded app at desktop and phone widths.

```sh
(cd frontend && npm ci && npm run lint && npm run typecheck && npm test && npm run build)
make build
```

For docs changes, build the site in a Python 3.11 virtual environment with the versions used in `.github/workflows/docs.yml`.

```sh
python -m pip install mkdocs==1.6.1 mkdocs-material==9.8.2
mkdocs build --strict
```

## Coding Guidelines

1. **Dual SQLite + PostgreSQL compatibility** — Every query in `internal/store/sqlstore/` must work identically on both SQLite and PostgreSQL. Always use `s.rebind(...)` to translate `?` placeholders to `$N` for PostgreSQL.
2. **Protocol-native accuracy** — Never introduce lossy schema flattening. New protocols should implement `engine.ContractEngine` with native parsing and variance-aware diffing.
3. **Append-only audit trail** — Preserve immutable `AuditEvent` logging for all contract publishing, ChangeSet creation, acknowledgment, withdrawal, and force-publish transitions.
4. **Tests required** — Add unit and integration tests for all new features and bug fixes, and verify `go test -race ./...` and `go vet ./...` pass cleanly before opening a PR.

## Submitting a Pull Request

1. Start a feature branch from `origin/main`. Keep commits focused. Never push directly to `main` or force-push a shared branch.
2. Run the checks above. Explain the behavior change, test coverage and any upgrade steps in the PR.
3. End the PR description with a `## Footnote` section containing 2–4 sentences of non-obvious trivia, fictional debate, a vegan recipe or a song parody. Do not reference tesserae.

## Measuring discovery changes

`make test-projects` scans each pinned public repository twice and checks expected calls, handlers and contract changes. It requires Git, jq and Helm. Set `TESSERA_SAMPLES_DIR` to a directory of checkouts named after the repositories to reuse local copies. The [CI workflow](https://github.com/ashita-ai/tessera/actions/workflows/ci.yml) also offers the `public_projects` input for manual runs.

Run `go test -run '^$' -bench '^BenchmarkAutoDetect$' -benchmem ./internal/discovery` to scan a synthetic catalog and a client with 120 distinct calls. To use an existing checkout, prefix the command with `TESSERA_BENCH_REPO=/path/to/project`. The benchmark reports the number of nodes, contracts and operation-level caller links alongside runtime and allocations. Check the counts before drawing conclusions about performance.

For agent and workspace performance, run `go test -run '^$' -bench '^BenchmarkWorkspaceImpact$' -benchmem -count=5 ./internal/cli`. Each request scans a client tree with 256 calls across nested directories alongside a standalone contract. The benchmark checks that the requested location survives sampling. Keep file and directory handles scoped to a single scan so later requests see edits.

Run the property tests as part of `go test ./...`. For longer sessions, run one target at a time.

```bash
go test -run '^$' -fuzz '^FuzzClientEvidence$' -fuzztime 10m ./internal/discovery
go test -run '^$' -fuzz '^FuzzAlternativeOrder$' -fuzztime 10m ./internal/engine/openapi
go test -run '^$' -fuzz '^FuzzSchemaIdentity$' -fuzztime 10m ./internal/engine/openapi
```

Use synthetic, minimal regression cases when a local checkout reveals a problem. Keep source files, private routes, environment values and repository paths out of fixtures and benchmark reports.

### Measure topology builds

Run `go test -run '^$' -bench '^BenchmarkBuildServiceGraph$' -benchmem ./internal/topology`. The in-memory SQLite fixture has 650 services, each with a 64 KiB document, 50 operations and an open review. Setup is excluded from the measurement. The benchmark fails if any node loses its operation count or pending review.

Run `go test -run '^$' -bench '^BenchmarkDrift$' -benchmem -count=5 ./internal/topology` to check drift at 150 and 1,500 services. Each service declares one call and makes one observed call. Every second caller uses a different operation from the one it declared. The benchmark checks both the whole catalog and a single producer. Compare the two sizes to spot a query that grows with all possible service pairs or loads the entire catalog for one service.
