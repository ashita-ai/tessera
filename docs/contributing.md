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
| `internal/cli/` | Cobra commands, terminal formatting, remote client, server wiring and demo seeding |
| `internal/localreview/` | Local Git review, history, impact, context, operation watches and explore sessions |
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

When changing HTTP routes in `internal/api/`, update `internal/api/openapi.yaml`.
The server embeds this file and serves it at `/openapi.yaml`. Run
`go test ./internal/api -run TestServedOpenAPIMatchesServerRoutes` to check
both directions of the route map and compare the served bytes with the file.
For the full checkout, inspect [HTTP coverage with MCP](guides/mcp-agents.md#find-gaps-in-http-coverage).
Temporary Explore endpoints live outside the server contract.

From the repository root, `make all` installs the pinned frontend dependencies, builds the UI into `internal/ui/dist/` (gitignored) and compiles the Go binary. After the UI has been built once, `make build` recompiles Go quickly without rebuilding the frontend. Use `make clean` to remove locally built executables; SQLite data and the local `internal/ui/dist/` build stay in place.

```sh
make all
./bin/tessera demo --addr 127.0.0.1:0
```

Follow the URL printed by the demo. The server uses in-memory SQLite and chooses a free loopback port. Stop it with Ctrl+C. To try a real project, run `./bin/tessera explore /path/to/project`.

## Run the checks

In a fresh checkout, run `make all` before the full Go suite. The browser tests in `TestExploreLocalMap` exercise the embedded application. If the UI assets are missing, the server returns HTTP 503. The CLI and MCP exercises can run with `make build` alone.

Run `bash scripts/check-bookshop.sh` to exercise the public first review with a temporary installation. It needs Go, Make, Git, Bash and jq. It checks the CLI and MCP results, the unchanged control and a clean follow-up review. The test leaves your installed copy untouched.

```sh
go vet ./...
go test -race -count=1 ./...
```

SQLite tests run locally by default. Set `TESSERA_TEST_POSTGRES` to the URL of an isolated test database to exercise both stores. The tests create tables and write fixtures. Keep credentials out of source control.

After UI changes, run the same frontend checks as CI, then rebuild the binary. Generated files under `internal/ui/dist/` are gitignored and built by CI and `make all`; do not commit them. Check your changes through the embedded app at desktop and phone widths.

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

## Reproduce the examples

Start in a source checkout with Node 22 and Git. These commands work before building Tessera. Each driver also accepts `--help`.

```sh
node scripts/last-page.mjs --http
node scripts/release-demo.mjs --otlp
node scripts/bookshop-demo.mjs --example rename
```

The first two commands print JSON. The last creates a temporary Git project and prints its path. Run `make build` from the Tessera checkout before comparing those examples with CLI or MCP results. Use the [delivery](getting-started/express.md) and [migration](guides/migrations.md) exercises to check actual response values and database rows alongside the review.

The [interactive bookshop](bookshop.html) is a self-contained HTML file. After `make build`, run `node scripts/bookshop-demo.mjs --check` with Node 22 to verify seven examples, nine client and server combinations and a server rollback. The repair replay uses one MCP session to check which findings remain after each of four edits. To inspect the conditional failure, create a disposable checkout with `shop=$(node scripts/bookshop-demo.mjs --example optional)`. Compare `node --experimental-strip-types "$shop/try.mjs"` with `node --experimental-strip-types "$shop/try.mjs" --empty`. For a rollback use `--example reader` and compare the updated storefront with and without `--base`. The TypeScript client calls the Go handler over loopback. The script also verifies the CLI and MCP results. To refresh captured excerpts after an intentional change, run `node scripts/bookshop-demo.mjs --write` and review the diff. With Chrome installed and frontend dependencies available, `node frontend/browser/bookshop.mjs` exercises the walkthrough offline at desktop and phone widths.

The [release walkthrough](release.html) demonstrates an OpenAPI addition that breaks a strict consumer. With Node 22 and the current binary, run `node scripts/release-demo.mjs --check` to replay four loopback requests, an OTLP trace, independent consumer approval and a deployment check against a disposable SQLite database. Use `--json` to inspect the selected fields or `--write` to refresh the HTML after reviewing a change. Run `node frontend/browser/release.mjs` for the offline Chrome checks. Use `node scripts/release-demo.mjs --browser` with a fresh frontend and binary build to exercise the signed publication in the running application. It opens the receipt at three widths, takes the page offline and checks a simulated mixed deployment against the recorded statement. The demo uses synthetic commit IDs for its two reader builds. The last stage opens a separate rollout review when a new consumer adds a condition. It checks both approvals, then withdraws one and verifies that the earlier decision can no longer clear deployment.

With Node 22, `make test-client` calls every method of Tessera’s frontend API against a local fetch stub. It compares the resulting HTTP methods and normalized paths with the static scan. It also calls local MCP to check five property reads in React, including two reads of different fields from the same Go handler. It makes no requests to a running server. Add argument fixtures in `scripts/check-client.mjs` for methods that require structured inputs.

Run `node --experimental-sqlite scripts/migration-demo.mjs` with Node 22
for the [database rollout](guides/migrations.md). For PostgreSQL, run
`node scripts/migration-demo.mjs --postgres` with the server tools on
your path. The driver creates a disposable database in each mode.

Run `bash scripts/shipping-demo.sh` to reproduce the
[Go reader exercise](getting-started/express.md). It compares one MCP
request with the default and stricter CLI reviews, then checks sixteen
POST responses and two control requests against compiled snapshots.

Use `node scripts/release-demo.mjs --traces` to reproduce the
[trace coverage table](guides/otel-setup.md). The fixture sends a
`traceparent` header over loopback. The replay changes delivery order,
timestamps and trace IDs to test which observations can affect a release.
Use `--otlp` to print a single unmodified batch. The Collector example is
optional. The automated check uses the embedded HTTP receiver directly.

The [missing orders example](last-page.html) uses the same five IDs in
every test. Run `node scripts/last-page.mjs --http` to check the HTTP
behavior alone, then `node scripts/last-page.mjs --check` to compare the
page with a fresh authenticated replay. Inspect `--json` before updating
the embedded capture with `--write`. The example verifies the IDs in
order, the server build on each page and the consumer's current signature.
Use `node frontend/browser/last-page.mjs` with Chrome and the frontend
dependencies installed to check the controls at four widths. Inspect
`review.trials` in the JSON to compare matching test counts, offline
verification and live deployment checks. When Billing removes its rule,
only the live check should change.
The check also verifies a saved receipt after shutdown and rejects a
modified JUnit file with the same passing cases. Run
`node scripts/last-page.mjs --evidence` to retain just the
[offline verification files](guides/verify-receipt.md).

## Measuring discovery changes

Run `make test-route-behavior` with Node 22 for an independent check on Go registration alerts. It builds two disposable `net/http` servers from a fixed driver, sends each old request to both over loopback, and then asks the local MCP server to review the change. It scores every exercised operation, including those with no Tessera finding. A failed request is a former 204 that now returns 404 or 405. Read `tp` and `fn` for the alerts and misses on these failures, `fp` and `tn` for the alerts and quiet cases on unchanged behavior. The generated cases fail the check on any mismatch.

For other route shapes, run `node scripts/check-route-behavior.mjs /path/to/openapi.json`. This prints a report for analysis. Use `TESSERA_BIN` to compare two builds on the same file. The script uses GET, POST, PUT, PATCH, DELETE, HEAD and OPTIONS under `paths`. It counts unsupported paths separately, normalizes parameter names and isolates each operation under a unique prefix. It never runs code from the supplied project. About one operation in thirty loses its registration or changes method by deterministic hash assignment. The six registration forms share a generator. These synthetic edits test specific failure modes and cannot estimate the real frequency of breaks or the time saved by agents. Keep fresh inputs aside for evaluating changes after development.

`make test-projects` scans each pinned public repository twice and checks expected calls, handlers and contract changes. It requires Git, jq and Helm. Set `TESSERA_SAMPLES_DIR` to a directory of checkouts named after the repositories to reuse local copies. The [CI workflow](https://github.com/ashita-ai/tessera/actions/workflows/ci.yml) also offers the `public_projects` input for manual runs.

Use the [Airflow reader comparison](getting-started/airflow.md#can-the-old-reader-accept-a-new-status) to inspect both response paths before running `node scripts/check-agent-release.mjs` with Node 22 and a fresh build for a complete release replay. It fetches the pinned Airflow revision and its first parent or reads both from `$TESSERA_AGENT_SAMPLES_DIR/airflow`. It reads enum members from the generated Python client as data. A strict test reader makes 20 loopback HTTP requests across two routes, two status values, two reader revisions and overlapping producer builds. The script never runs downloaded code. It uses synthetic responses and consumer policies with disposable SQLite and separate team keys. Compare the passing historical Git gate, the producer's compatible check, the consumer's failed report, and the signed approval after updating the reader. The gate rejects the previous reader and a mixed deployment, then accepts the tested revision alone. A final synthetic publication adds an unrelated route. The direct comparison from the original parent still needs the signed check even though the final step alone needs none. The replay checks named cases for both serving builds and rejects a report relabeled for a different artifact. It exercises a pinned policy at publication and again with separate terms at direct rollout. Changing the policy or omitting the required inventory fails the gate. A fresh signed approval clears that step until the consumer blocks it. The JSON includes response sizes for the local plan, shared preview, check, publication, acknowledgment, direct comparison and rollout status.

With Node 22, run `make test-agent-projects` to exercise a real MCP session on eight revisions from seven public repositories. Run `node scripts/check-agent-projects.mjs --plans` to include proposed operation changes, test evidence and an invalid-contract control. Add `--traffic` to check synthetic 404 counts against three neighboring Airflow routes and their actual OpenAPI status selectors. Add `--queues` to follow a Protobuf field through the Go encoder into a Kafka record and check both subscribers in `open-telemetry/opentelemetry-demo`. Include that extra checkout as `opentelemetry-demo` for offline runs. Add `--sql` to check physical read and insert sites in `bank-of-anthos` and `libredesk`. The second Libredesk revision checks five queries that use a new column, a migration backfill and a neighboring query that still selects only the ID. Include those two extra checkouts for offline runs. This downloads large Git objects into a temporary directory. The script reads blobs without running project code. To work offline, set `TESSERA_AGENT_SAMPLES_DIR` to a directory with repositories named `ollama`, `airflow-client-python`, `airflow`, `snowflake-rest-api-specs`, `iceberg`, `cassandra` and `elasticsearch`. Include each commit in `scripts/check-agent-projects.mjs` and its first parent. Snowflake and Libredesk each need two pairs. The checkout can be at a different revision.

The optional experiment below compares the original MCP text with YAML and TOON after checking that both alternatives decode to the same value. It counts each answer once, without the protocol envelope, schemas or duplicate structured content. These counts depend on the workload, tokenizer and client.

```bash
make build
(
  set -e
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  node scripts/check-agent-projects.mjs --jsonl > "$tmp/replies.jsonl"
  npm install --prefix "$tmp" --ignore-scripts @toon-format/toon@4.4.0 yaml@2.9.1 js-tiktoken@1.0.21
  cp scripts/count-agent-tokens.mjs "$tmp/"
  node "$tmp/count-agent-tokens.mjs" < "$tmp/replies.jsonl"
)
```

Run `go test -run '^$' -bench '^BenchmarkAutoDetect$' -benchmem ./internal/discovery` to scan a synthetic catalog and a client with 120 distinct calls. To use an existing checkout, prefix the command with `TESSERA_BENCH_REPO=/path/to/project`. The benchmark reports the number of nodes, contracts and operation-level caller links alongside runtime and allocations. Check the counts before drawing conclusions about performance.

For agent and workspace performance, run `go test -run '^$' -bench '^BenchmarkWorkspaceImpact$' -benchmem -count=5 ./internal/localreview`. Each request scans a client tree with 256 calls across nested directories alongside a standalone contract. The benchmark checks that the requested location survives sampling. Keep file and directory handles scoped to a single scan so later requests see edits. Use `-bench '^BenchmarkWorkspacePreflight$'` to compare three separate caller checks with one batch. Both variants verify the highlighted location for each caller.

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
