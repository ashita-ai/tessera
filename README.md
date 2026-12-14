<p align="center">
  <img src="assets/logo.png" alt="Tessera" width="200">
</p>

<h3 align="center">Map service calls and find out who a breaking change affects</h3>

<p align="center">
  <a href="#60-second-quickstart">Quickstart</a> &bull;
  <a href="#auto-discovery">Auto-Discovery</a> &bull;
  <a href="#protocol-native-engines">Protocol Engines</a> &bull;
  <a href="#cli-reference">CLI</a> &bull;
  <a href="#mcp-for-ai-agents">MCP</a> &bull;
  <a href="https://ashita-ai.github.io/tessera">Documentation</a>
</p>

---

**Tessera** follows a call from the client to the server handler, compares OpenAPI, Protobuf and GraphQL contracts, and shows which consumers depend on a changed operation or field. You can use it locally with just a repository. Add OpenTelemetry traces to compare the map with live traffic and coordinate breaking changes with downstream teams.

## 60-Second Quickstart

### Start with your repository

[Install a binary](docs/getting-started/installation.md) or run `make build` and `export PATH="$PWD/bin:$PATH"` from the Tessera checkout. The web UI is embedded. In the project you want to map, run

```bash
tessera explore .
```

Open the address printed in the terminal. If Tessera finds a specific call, choose **Follow** to see its source file and line. Select **Find operation** on the upstream dependency to check the matching handler and contract. For a broader view, open **View scan report** and search for a service, route or file.

**Have separate checkouts or just a spec?** Pass the paths together. For an offline example from the Tessera checkout, run

```bash
tessera explore testdata/storefront testdata/specs/catalog.yaml
```

Follow `GET /books` from the TypeScript client to the catalog's response schema. Neither service needs to be running. Substitute your own project directories and API files to [map a workspace](docs/getting-started/quickstart.md#map-separate-projects-and-api-files).

The [Airflow walkthrough](docs/getting-started/airflow.md) follows `GET /api/v2/version` from a TypeScript caller to a Python handler. Here’s what the provider page shows.

![Airflow's version handler, response fields and status code in Tessera](docs/assets/airflow-operation.png)

The map runs on a free loopback port and lives in memory. Your checkout and configured database stay untouched. Press Ctrl+C to discard the session. To try a complete change review with sample data, run [`tessera demo`](#try-a-complete-review-without-a-project).

### Add live traffic or check a change

To watch calls arrive, open **Connect local traces** on the map. Copy the two settings into your instrumented apps on the same machine. Set each app's `OTEL_SERVICE_NAME` to match the map, restart the apps and make a request between them. The map refreshes every five seconds while this panel is open.

**Server requests** counts requests received by instrumented services. **Calls between nodes** counts traced dependencies, including database calls. A single request can show up in both totals. If you see server requests without any callers, check that the client is instrumented and propagates trace context.

In a Git checkout, choose **Review changes** to compare tracked contract edits with `HEAD`. Stage new files first. To include commits on your branch, start with `tessera explore . --base origin/main`. After fixing an issue, choose **Check again**. Reviews read the working tree and leave the initial map and incoming traces untouched.

**Starting with a clean checkout?** Choose **Recent changes** on the map to look back through up to 100 first-parent commits. Open a result to see what changed and which code to check. To explore the architecture at that exact revision, run `tessera explore . --head <commit>` and open **Review changes**. The map uses the selected commit. Your checkout stays untouched.

For a rendered Kubernetes chart, try `helm template shop ./chart | tessera explore --k8s - -n shop`. This previews the workloads locally without contacting a cluster. If you already have kubectl access, [import a namespace from your workstation](docs/guides/docker.md#import-from-your-workstation) into a running server.

### Work from the terminal

```bash
tessera scan .
tessera review --base HEAD
```

**Scan** lists services, owners, routes and inferred dependencies. Use `tessera scan . --format json` to follow each `route_matches` entry from an OpenAPI operation to the source file and line. It works on a local directory without a server or manifest. Inferred routes are a starting point. Check them against your real API.

**Review** compares tracked contract files in the working tree with a local Git commit. Stage new files first. Use `--base origin/main` to include committed branch changes or `--format json` for CI. Each breaking change comes with a migration suggestion. A nonzero exit means a break or a check failure. This offline review checks OpenAPI and GraphQL schemas as well as Protobuf services and their local imports.

When tracked Go source changes, **Review** also checks JSON fields on matching structs. For instance, changing a key from `currency` to `currency_code` can leave an older reader with an empty value after successful decoding. Inspect the example payload, then follow the base references to the specific functions that read or write the message. Use `--fail-on-wire` to require review of these findings and incomplete comparisons in CI.

Add `--callers` to find possible HTTP and gRPC callers of breaking operations. Try `tessera review --base origin/main --callers` from the repository root. Source locations refer to the base commit, so the report can still point to calls you have removed on your branch. Check other repositories and live traffic for callers outside the scan.

If you changed a handler without editing its contract, choose **Check HTTP routes** inside the review or run `tessera review --routes`. Tessera looks for registrations that disappeared from tracked source, with the previous handler location and any matching callers. Verify these findings before removing a route from a published contract.

To check an edit against a local baseline, run `tessera explore . --port 9440` **before** changing the spec. Leave it running and edit the spec in another terminal. Run `tessera check --server http://127.0.0.1:9440 --require-baseline --service NAME --interface INTERFACE --spec PATH` using the names from the scan. This checks against the in-memory contracts and available consumer evidence.

### Try a complete review without a project

```bash
tessera demo
```

1. Open [ChangeSets](http://127.0.0.1:9440/changesets) and select **Drop currency field & retire legacy-export**.
2. Open Billing’s migration plan and copy the verification steps. Billing reads `currency`. Checkout uses the same endpoint and only reads `id`, `status` and `total_cents`.
3. Enter a migration plan, then select **Migrating** to save it. Review the saved response. Select **Approve** to simulate a completed migration. Check the published version and the [audit log](http://127.0.0.1:9440/audit).

You can also follow the review in a second terminal. Run `tessera changeset list --query currency`, then paste the `show` command printed below the results. The plan explains which caller to update and what to test before approving.

The demo uses an in-memory database, sample traffic and loopback HTTP. Stop it with Ctrl+C and run it again to reset. For a collector integration, use `tessera serve --db sqlite://:memory: --seed-demo` to also start OTLP gRPC on port 4317.

---

## Architecture

```mermaid
flowchart LR
  subgraph Sources["Auto-Discovery Inputs"]
    OTEL["OpenTelemetry Traces<br/>gRPC :4317 &middot; HTTP /v1/traces"]
    REPOS["Git Repos &amp; Local Scans<br/>tessera.yaml &middot; Compose &middot; K8s<br/>OpenAPI &middot; .proto &middot; .graphql"]
    CI["CI / PR Gates<br/>tessera check &middot; publish"]
  end

  subgraph Binary["Tessera v2 Single Static Go Binary (:9440)"]
    OTLP["OTLP Receiver<br/>CLIENT &rarr; SERVER Correlation"]
    ENG["Protocol-Native Engines<br/>OpenAPI 3.x &middot; protocompile<br/>gqlparser &middot; SLO Diff"]
    COORD["Atomic ChangeSet Coordinator<br/>Field-Aware Impact &amp; Acks"]
    DRIFT["Drift &amp; Shadow API Engine<br/>Shadow &middot; Zombie &middot; SLO Breaches"]
    API["REST v1 API &middot; /docs &middot; /openapi.yaml"]
    UI["Embedded React + D3 UI"]
    MCP["MCP Server<br/>stdio &amp; POST /mcp"]
  end

  subgraph Outputs["Storage & Notifications"]
    DB["SQLite (embedded)<br/>or PostgreSQL"]
    HOOKS["Signed Webhooks (HMAC-SHA256)<br/>&amp; Slack Block Kit"]
    AGENTS["AI Coding Agents<br/>Claude Code &middot; Cursor &middot; Antigravity"]
  end

  OTEL --> OTLP --> DRIFT
  REPOS --> ENG
  CI --> API
  ENG --> COORD
  OTLP --> COORD
  COORD --> DB
  DRIFT --> DB
  COORD --> HOOKS
  API --> UI
  MCP --> AGENTS
```

---

## Auto-Discovery

Tessera builds and maintains your service contract graph across **three layers** so you never have to hand-maintain spreadsheets of service dependencies:

1. **Live OTLP Trace Receiver (`:4317` gRPC & `/v1/traces` HTTP)**
   Ingests standard OpenTelemetry spans (protobuf or JSON) and correlates `CLIENT` &rarr; `SERVER` spans into `consumer -> producer -> operation` edges with call counts, error rates, and p50/p95/p99 latencies. Unknown services are auto-discovered zero-touch.
2. **Git Repository Sync & Local Scanner (`/api/v1/repos`, `/api/v1/discover/scan`)**
   Polls connected Git repositories (or scans directories locally) to discover `tessera.yaml` manifests, `docker-compose.yml` (`services:`, `depends_on:`, service URLs), Kubernetes manifests, OpenAPI 3.x specs, `.proto` files, `.graphql` schemas, and `CODEOWNERS`.
3. **Drift & Shadow API Reconciliation (`/api/v1/topology/drift`)**
   Continuously compares published contracts against live OTLP traffic to surface:
   - `shadow_operation` — live traffic hitting undocumented endpoints
   - `zombie_operation` — inactive operations to investigate after checking telemetry coverage
   - `undeclared_consumer` — live callers not registered as declared dependencies (one-click promote via `POST /api/v1/discover/promote-edge`)
   - `stale_dependency` — declared dependencies with zero observed calls
   - `slo_breach` — live p99 latency or error rate violating contracted SLO guarantees

### Map a Kubernetes application

Preview a rendered chart locally without granting cluster access.

```bash
helm template my-app ./chart --namespace shop | tessera discover k8s --file - -n shop
tessera discover k8s --file manifests.yaml --format json
```

For a deployed application, run `tessera discover k8s --context dev -n shop`. The preview reads your local kubectl context. With `--import` or in the browser, **the server** runs kubectl using its own credentials. See the [discovery guide](docs/guides/docker.md#map-a-kubernetes-application) for permissions and limits.

---

## Protocol-Native Engines

Tessera never flattens service specs into lossy JSON Schema. Each protocol runs a native compiler/parser with accurate compatibility semantics:

| Engine | Implementation | What It Catches |
|---|---|---|
| **OpenAPI 3.0 / 3.1** | Native `$ref` resolver + directional variance differ | Contravariant request tightening (new required fields/params, narrowed types/constraints, removed enum values, auth added) vs. covariant response regressions (removed fields, widened types, required &rarr; optional, non-null &rarr; nullable, removed `2xx` status codes). |
| **gRPC / Protobuf** | `bufbuild/protocompile` (no `protoc` required) | Wire tag renumbering, wire tag reuse, incompatible binary wire encodings (`int64` &rarr; `sint64`, `fixed64`), unary/streaming flips, `oneof` and cardinality changes, package renames, enum removals. |
| **GraphQL SDL** | `vektah/gqlparser/v2` real AST differ | Removed types/fields/args/enum values, covariant output nullability breaks (`String!` &rarr; `String`), contravariant input tightening (`String` &rarr; `String!`), new required arguments without defaults. |
| **Operational / SLO** | Native guarantee differ | Relaxed `latency_p99_ms` / `latency_p95_ms` / `max_error_rate_pct`, lowered `availability_pct`, tightened `rate_limit_rps`, changed `auth_scheme`, removed `idempotent` guarantee, shortened `deprecation_days`. |

### Consumer-Aware Atomic ChangeSets

- **One atomic ChangeSet per submission** covering changed interfaces. Retrying an identical pending review returns the existing proposal.
- **Consumer `used_fields` filtering** prevents false-positive blocks when a removed response field isn't used by a downstream caller.
- **Missing consumer coverage** holds a breaking proposal for manual review by default. [Review options](docs/concepts/changesets.md#when-a-review-stalls)
- **Stale review protection** prevents approval or forced publication when the baseline or consumer impact changes. Choose **Preview rebase** for a newer contract or **Refresh review** for a change in callers. Both replacement flows start a new review with no approvals.
- **Per-consumer acknowledgments** (`approved`, `migrating`, `blocked`) with migration deadlines and notes. When all blocking consumers approve and affected traffic has known callers, Tessera auto-publishes all contracts in the ChangeSet atomically.
- **Admin `force-publish`** escape hatch (mandatory reason, written to the append-only audit log) + **HMAC-SHA256 signed webhooks** (with SSRF protection) and **Slack Block Kit** alerts.

---

## CLI Reference

| Command | Purpose | Example |
|---|---|---|
| `tessera explore` | Start a temporary local browser map | `tessera explore .` |
| `tessera explore` | Combine local projects and API files | `tessera explore ./web ./orders ./catalog.yaml` |
| `tessera scan` | Map local services and dependencies | `tessera scan .` |
| `tessera review` | Check tracked contract changes against a local Git revision | `tessera review --base origin/main` |
| `tessera demo` | Try a pending proposal on loopback | `tessera demo` |
| `tessera serve` | Start HTTP server (`:9440`), OTLP/gRPC (`:4317`), embedded UI, `/v1/traces`, `/mcp`, `/docs` | `tessera serve --addr :9440 --otlp-grpc :4317 --db sqlite://./tessera.db` |
| `tessera diff` | Offline protocol-native diff (auto-detects protocol; exits `1` on breaking) | `tessera diff old.yaml new.yaml --mode backward --format table` |
| `tessera check` | CI / PR compatibility & live blast-radius dry-run gate (`table`, `markdown`, `json`) | `tessera check --service orders-api --spec api/openapi.yaml --format markdown` |
| `tessera changeset list` | Search pending proposals | `tessera changeset list --query currency` |
| `tessera changeset show` | Inspect migration plans, responses and conflicts | `tessera changeset show ID` |
| `tessera changeset ack` | Record a consumer response | `tessera changeset ack ID --consumer billing-svc --response migrating` |
| `tessera changeset refresh` | Start a fresh review when consumer impact changes | `tessera changeset refresh ID` |
| `tessera changeset rebase` | [Preview a three-way merge](docs/guides/ci-cd.md#merge-a-stale-proposal) when a newer contract has shipped | `tessera changeset rebase ID` |
| `tessera changeset withdraw` | Close an obsolete draft | `tessera changeset withdraw ID --confirm` |
| `tessera publish` | Auto-publish compatible updates or open an atomic ChangeSet on breaking changes | `tessera publish --manifest tessera.yaml --ref "PR#412" --actor alice` |
| `tessera map` | Print live service topology from server or scan a local repo for specs & `CODEOWNERS` | `tessera map` / `tessera map --local .` |
| `tessera mcp` | Run embedded JSON-RPC 2.0 MCP server over stdio for AI coding agents | `tessera mcp --db sqlite://./tessera.db` |

---

## Pointing OpenTelemetry at Tessera

Send traces directly to Tessera's embedded OTLP receivers:

- **OTLP/gRPC**: `tessera:4317`
- **OTLP/HTTP** (protobuf or JSON): `http://tessera:9440/v1/traces`

OpenTelemetry Collector exporter snippet:

```yaml
exporters:
  otlp/tessera:
    endpoint: tessera:4317
    tls:
      insecure: true

service:
  pipelines:
    traces:
      exporters: [otlp/tessera]
```

Or configure any OpenTelemetry SDK directly via environment variable:

```bash
export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT="http://localhost:9440/v1/traces"
```

---

## MCP for AI Agents

Tessera ships an embedded **Model Context Protocol (MCP)** server over both **stdio** (`tessera mcp`) and **HTTP** (`POST http://localhost:9440/mcp`). It offers six read-only tools.

- `tessera_service_map` — live service topology with call counts & latencies
- `tessera_blast_radius` — direct & transitive downstream services impacted by a service or operation
- `tessera_check_contract` — dry-run proposed OpenAPI, `.proto`, or GraphQL specs before editing code
- `tessera_drift_report` — shadow APIs, zombie operations, undeclared consumers, and live SLO breaches
- `tessera_pending_changesets` — open breaking-change proposals awaiting acknowledgments
- `tessera_get_changeset` — the proposal, migration plans, responses and conflicts for a `changeset_id`

Add Tessera to Claude Code, Cursor, or Antigravity (stdio):

```json
{
  "mcpServers": {
    "tessera": {
      "command": "tessera",
      "args": ["mcp", "--db", "sqlite:///path/to/tessera.db"]
    }
  }
}
```

Or connect an HTTP client to `POST http://localhost:9440/mcp`. When authentication is enabled, include a read key.

---

## Docker & PostgreSQL

Run Tessera with PostgreSQL 16 via Docker Compose:

```bash
docker compose up --build
```

Or run the minimal Alpine container directly with embedded SQLite:

```bash
docker build -t tessera:local .
docker run -p 127.0.0.1:9440:9440 -p 127.0.0.1:4317:4317 \
  -v tessera_data:/data \
  -e DATABASE_URL=sqlite:///data/tessera.db \
  tessera:local
```

To scale on PostgreSQL, set `DATABASE_URL`:

```bash
export DATABASE_URL="postgres://tessera:tessera@localhost:5432/tessera?sslmode=disable"
export AUTH_DISABLED="false"
tessera serve --addr :9440 --otlp-grpc :4317
```

---

## Configuration

| Variable | Description | Default |
|---|---|---|
| `TESSERA_HTTP_ADDR` | HTTP listen address (REST API, Web UI, OTLP/HTTP, MCP, `/docs`) | `:9440` |
| `TESSERA_OTLP_GRPC_ADDR` | Embedded OTLP/gRPC trace receiver address (`off` to disable) | `:4317` |
| `DATABASE_URL` | `sqlite://./tessera.db`, `sqlite://:memory:`, or `postgres://...` | `sqlite://./tessera.db` |
| `AUTH_DISABLED` | Disable API key checks for local dev (`false` in production) | `true` |
| `ENVIRONMENT` | Deployment label (`development` or `production`) | `development` |
| `TESSERA_ZOMBIE_DAYS` | Days of zero traffic before flagging a contracted operation as zombie | `30` |
| `TESSERA_ZERO_TRAFFIC_AUTOPASS` | Allow a breaking change with no known callers only when the service has no observed calls | `false` |
| `WEBHOOK_SECRET` | Default HMAC-SHA256 signing secret for outbound webhooks | *(empty)* |
| `WEBHOOK_ALLOWED_DOMAINS` | Comma-separated domain allowlist for outbound webhooks | *(all public)* |
| `TESSERA_ALLOW_PRIVATE_WEBHOOKS` | Permit webhook delivery to loopback/private IPs (local dev only) | `false` |
| `CORS_ALLOWED_ORIGINS` | Comma-separated CORS origins | `*` |

---

## Documentation

Full documentation lives in [`docs/`](docs/) and at [ashita-ai.github.io/tessera](https://ashita-ai.github.io/tessera):

- [Quickstart](docs/getting-started/quickstart.md) &bull; [Installation](docs/getting-started/installation.md) &bull; [Auto-Discovery](docs/getting-started/auto-discovery.md)
- [Native Contract Engines](docs/concepts/native-contracts.md) &bull; [Atomic ChangeSets](docs/concepts/changesets.md) &bull; [Drift Detection](docs/concepts/drift-detection.md)
- [CI/CD Integration](docs/guides/ci-cd.md) &bull; [OpenTelemetry Setup](docs/guides/otel-setup.md) &bull; [MCP for AI Agents](docs/guides/mcp-agents.md)
- [REST v1 API Reference](docs/api/reference.md)

## License

Apache License 2.0
