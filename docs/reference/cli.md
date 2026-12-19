# CLI Reference

Tessera ships as a single static binary (`tessera`) containing the CLI, embedded web UI, local static analyzer, shared registry server, and MCP server.

Run `tessera <command> --help` for full flag details on any subcommand.

## Environment Variables

Client commands talking to a shared Tessera server read these environment variables (overridden by `--server` and `--api-key`):

| Variable | Default | Purpose |
|---|---|---|
| `TESSERA_URL` | `http://localhost:9440` | Base URL of the Tessera server |
| `TESSERA_API_KEY` | *(empty)* | API key sent in the `X-API-Key` header |

See [Configuration](../getting-started/configuration.md) for server environment variables.

---

## Local & Offline Commands

These commands run directly against your files and Git history with no database or server required.

| Command | Purpose | Common Example |
|---|---|---|
| `tessera init [dir]` | Read-only repo inspection; prints ready-to-use MCP config, agent instructions (`--agents`), GitHub Actions CI (`--ci`), or Docker-wrapped MCP (`--docker <image>`) | `tessera init .` / `tessera init --ci --agents` |
| `tessera preflight [file[:line] ...]` | One-call impact trace and diff check (up to 8 locations), or tracked diff / recent history review when called with no paths | `tessera preflight -f text src/api.ts:42` |
| `tessera explore [path ...]` | Launch a temporary in-memory browser UI for one or more local checkouts, API files, `--workspace`, or `--k8s` manifests | `tessera explore .` |
| `tessera review [dir]` | Compare tracked contract edits, Go JSON structs, and HTTP routes (`--routes`) against a Git revision (`table`, `json`, `brief`, `markdown`) | `tessera review --base origin/main -f brief` |
| `tessera repair` | Prioritize breaking findings, suggest rollout order, locate candidate tests (`--tests`), and diff progress after edits (`--snapshot` / `--since`) | `tessera repair -f text` |
| `tessera watch [dir]` | Preview operation changes from `tessera-watches.json` (and optionally send Slack alerts with `--notify` + `--baseline-rules`) | `tessera watch --base origin/main --head HEAD --baseline-rules` |
| `tessera scan [path ...]` | Discover services, contracts, HTTP routes, dependencies, and `CODEOWNERS` across local projects | `tessera scan . --format json` |
| `tessera diff <old> <new>` | Offline protocol-native diff for OpenAPI, Protobuf (`.proto`), or GraphQL SDL; exits `1` on breaking changes | `tessera diff old.yaml new.yaml --mode backward` |
| `tessera mcp` | Start the MCP server over stdio (`--local`, `--git-root`, `--workspace`, `--db`, or `--print-config`) | `tessera mcp --local . --print-config` |
| `tessera demo` | Start an ephemeral loopback server with sample services, traffic, and a pending ChangeSet | `tessera demo --addr 127.0.0.1:0` |
| `tessera usage` | Inspect local MCP tool metrics and explicit call ratings (`usage rate`, `usage clear`) | `tessera usage --days 7` |

### Key `review` & `preflight` Flags

- `--base <rev>` — Base Git revision (default `HEAD`, or first parent when `--head` is set).
- `--head <rev>` — Compare a committed revision instead of tracked working-tree edits.
- `--freeze` — Stricter compatibility freeze gate (also fails on missing HTTP registrations, Go JSON advisories, and incomplete checks).
- `--routes` / `--callers` — Check for removed HTTP handlers and trace callers at the base commit (enabled by default in `-f brief` and `-f markdown`).
- `--fail-on-wire` — Fail with nonzero exit code on Go JSON field advisories or incomplete wire comparisons.
- `--server <url>` / `--environment <env>` — Optionally enrich local reviews with read-only cross-repo consumers from a Tessera server.

---

## Discovery & Infrastructure Commands

| Command | Purpose | Common Example |
|---|---|---|
| `tessera discover docker` | Inspect running Docker containers to map services, databases, queues, and links | `tessera discover docker --format json` |
| `tessera discover k8s` | Map Kubernetes workloads and Services from rendered YAML/Helm (`--file -`) or `kubectl` (`--context`), with optional `--import` or `--import-local` | `helm template app ./chart \| tessera discover k8s --file - -n shop` |
| `tessera map` | Print live service topology from a Tessera server, or scan a local directory with `--local` (`table`, `json`) | `tessera map` / `tessera map --local . -f json` |

---

## Shared Registry & Server Commands

These commands run or talk to a persistent Tessera server (`SQLite` or `PostgreSQL`).

| Command | Purpose | Common Example |
|---|---|---|
| `tessera serve` | Start the HTTP REST API (`:9440`), embedded UI, OTLP/HTTP (`/v1/traces`), OTLP/gRPC (`:4317`), and HTTP MCP (`/mcp`) | `tessera serve --addr :9440 --db sqlite://./tessera.db` |
| `tessera check` | Dry-run compatibility diff and live blast-radius gate against active contracts (`table`, `markdown`, `json`, `brief`); exits `1` if review is required | `tessera check --manifest tessera.yaml --require-baseline -f markdown` |
| `tessera publish` | Publish compatible updates automatically or open an atomic ChangeSet on breaking changes (supports `--check-token`, `--review-build`) | `tessera publish --manifest tessera.yaml --ref "PR#412"` |

### `tessera changeset` Subcommands

Manage breaking-change proposals and consumer responses:

| Subcommand | Purpose |
|---|---|
| `tessera changeset list` | List pending ChangeSets, newest first (filter with `--query`, `--status`, `--service`) |
| `tessera changeset inbox` | List pending proposals awaiting a specific downstream consumer service |
| `tessera changeset show <id>` | Inspect diff changes, migration steps, coverage gaps, conflicts, and current acknowledgments |
| `tessera changeset ack <id>` | Record a consumer response (`approved`, `ready`, `migrating`, `blocked`), optional `--if-response`, `--deadline`, `--notes`, `--attestation` |
| `tessera changeset finalize <id>` | Publish as the producer team once all required consumers consent and at least one chose `ready` (`--if-review`) |
| `tessera changeset refresh <id>` | Replace a pending proposal when consumer impact changes (`CHANGESET_IMPACT_CHANGED`) |
| `tessera changeset rebase <id>` | Preview a three-way merge when a newer baseline shipped (`CHANGESET_STALE`), or apply it with `--apply <token>` |
| `tessera changeset withdraw <id>` | Close an obsolete draft (`--confirm`) |

### `tessera dependency` Subcommands

Declare consumer dependencies and release conditions:

| Subcommand | Purpose |
|---|---|
| `tessera dependency list` | List dependency edges filtered by `--consumer` and/or `--producer` |
| `tessera dependency declare` | Declare a consumer's dependency on a producer interface, operation, and optional `--used-fields` |
| `tessera dependency condition <id>` | Attach or update a release condition (`operation_change`, `interface_change`, `signed_operation_change`, `signed_interface_change`, `off`) |
| `tessera dependency inspect <id>` | Inspect a standing declaration and compute its SHA-256 agreement digest for deployment pinning |

### `tessera release` Subcommands

Inspect publication receipts, sign consumer checks, and enforce deployment gates:

| Subcommand | Purpose |
|---|---|
| `tessera release show` | Fetch a recorded publication or proposal receipt (`--contract` or `--changeset --proposed`) |
| `tessera release attest` | Sign a consumer test result (Ed25519) binding the proposal, JUnit test report, commits, and producer artifacts |
| `tessera release verify-check` | Offline verification of a consumer's signed attestation against trusted public keys and JUnit reports |
| `tessera release policy <file>` | Parse and hash a JSON deployment policy file (`policy_sha256`) offline |
| `tessera release plan <file>` | Expand required JUnit test case names from a policy against deployed commits and artifacts |
| `tessera release verify` | Offline verification of a saved publication receipt, signatures, specs, and optional rollout archive |
| `tessera release gate` | Live pre-deployment gate verifying the saved receipt, policy, deployed baselines (`--from-contract`), and current registry holds |
| `tessera release rollout` | Manage direct rollout reviews (`preview`, `propose`, `show`, `respond`) when skipping versions or adding post-publication conditions |

See [CI/CD & PR Gates](../guides/ci-cd.md) and [Release Governance & Signed Checks](../guides/release-gates.md) for complete examples.
