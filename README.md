<p align="center">
  <img src="assets/logo.png" alt="Tessera" width="200">
</p>

<h3 align="center">What might break if I ship this change?</h3>

<p align="center">
  <a href="#60-second-quickstart">Quickstart</a> &bull;
  <a href="#mcp-for-ai-agents">Connect an agent</a> &bull;
  <a href="docs/getting-started/airflow.md">Explore Airflow</a> &bull;
  <a href="docs/guides/ci-cd.md">CI</a> &bull;
  <a href="https://ashita-ai.github.io/tessera">Documentation</a>
</p>

**Tessera helps coding agents find the consumers of a change and check their release requirements.** Start locally to trace a line to its callers, handlers and contracts. A shared registry lets downstream teams require evidence for the builds you intend to ship.

Suppose Orders drops `currency` from `GET /orders/{id}`. Two services call it. Checkout declares that it reads other fields. Billing reads `currency`. Tessera gives Payments a specific question and a test to run before approving.

![Tessera asks Payments to verify Billing against a response without currency and shows the surrounding services](docs/assets/review.png)

Choose a failure to investigate. The examples run entirely in your browser. In a checkout you can also open the HTML files under `docs/` offline.

| What did the first check miss? | Try it |
| --- | --- |
| All requests returned 200, but three orders went missing. | [Switch builds between pages](https://ashita.ai/tessera/last-page.html) or [reproduce the failure locally](docs/getting-started/missing-orders.md). |
| A renamed field left a storefront with blank titles. | [Trace a reader in the bookshop](https://ashita.ai/tessera/bookshop.html) and compare rollout orders. |
| An optional field passed contract review and broke a strict reader. | [Test a rolling deployment](https://ashita.ai/tessera/release.html) and check the signed evidence. |

## 60-Second Quickstart

[Install Tessera](docs/getting-started/installation.md) or run `make install` from this checkout with Go, Node.js 22 and Make. The CLI, agent server and browser UI ship together.

```sh
# From the Tessera source directory on macOS or Linux
make install
export PATH="$HOME/.local/bin:$PATH"

# From the project you want to understand
cd /path/to/project
tessera preflight
```

Read the JSON report. It checks tracked edits against `HEAD` or looks for recent changes on a clean checkout. To follow a call, run `tessera preflight path/to/client.ts:42` with a real file and line. Look at `impact` for source locations and `matched_review` for related findings. The gate covers the entire comparison. Add `-f text` for a terminal view. [Check several locations together](docs/guides/mcp-agents.md#check-a-caller-handler-and-control-together) by passing up to eight paths with optional line numbers.

Try it in Tessera itself. Locate the property read by expression so the example follows the code when imports move.

```sh
page=frontend/src/pages/ServiceDetailPage.tsx
line=$(awk 'index($0, "usePendingReviews(detail?.service.id)") {print NR; exit}' "$page")
./bin/tessera preflight -f text "$page:${line:?expected a service read}"
```

Follow `service` through `api.getService` to `GET /api/v1/services/{id}` and the Go response key. [Check the adjacent read](docs/guides/mcp-agents.md#follow-an-imported-http-client) to see how the same component uses two different fields.

For a browser view, run `tessera explore .` and open the printed URL. Use **API map → Trace code** to follow a call from a file and line, or **Recent changes** to investigate a clean Git checkout. Stop the temporary server with Ctrl+C. No live traffic, database setup or running application is required.

**Want a known result first?** [Trace a broken bookshop client](docs/getting-started/first-review.md) in a disposable checkout. To try a team approval flow without any files, run `tessera demo`.

| Question | Where to start |
|---|---|
| Who could break if I edit this line? | Run `tessera preflight file:line` or [connect a coding agent](#mcp-for-ai-agents). |
| What changed in my working tree? | `tessera review -f brief` compares tracked files with `HEAD`. Stage new files first. |
| What changed in the latest commit? | `tessera review --head HEAD -f brief` compares with the first parent. |
| How do I gate pull requests in CI? | Add `ashita-ai/tessera@v2` for [sticky PR comments without a server](docs/guides/ci-cd.md#github-action-no-server-required), or run `tessera review -f markdown`. |
| How do I alert the team? | In `tessera explore .` choose **API map → Watch** and [export a rule for CI](docs/guides/ci-cd.md#watch-an-operation). |
| Would this commit pass a freeze? | `tessera review --freeze --head HEAD -f brief` runs [stricter checks](docs/guides/ci-cd.md#test-a-contract-freeze). |

## MCP for AI Agents

For a user-wide entry, use `tessera mcp --git-root --print-config` if your client [starts a new connection inside each checkout](docs/guides/mcp-agents.md#follow-the-checkout-where-the-agent-starts). For a fixed project, run the following from its root. The resulting path stays fixed even when you open another project.

```sh
tessera mcp --local . --print-config
```

Add the `tessera` entry to your client’s `mcpServers` settings. If it uses a different format, copy the generated command and arguments into its stdio settings. The client starts Tessera. Local mode works offline without a database or a running application. [Setup and examples](docs/guides/mcp-agents.md#connect-a-checkout)

Try asking your agent this question.

> Find a recent change that could break a consumer. Show the call site, what the reader expects, and the smallest test that would settle it. Tell me which part still needs a decision.

1. **Start in one call** with [`tessera_preflight`](docs/guides/mcp-agents.md#tool-sequence). Pass a project-relative `file` (and optional `line`) to combine impact tracing with any matching tracked diff findings and ready-to-use `watch_targets`. Pass `locations` for a caller, handler and control in one scan. Omit both to review tracked changes, or on a clean checkout to surface recent breaking commits whose `head_commit` works immediately on the next call.
2. **Drill down on a line or symbol** with [`tessera_impact`](docs/guides/mcp-agents.md#trace-a-line-of-code) for a project-relative `file` and optional `line`. See the handler, contract, possible callers and conflicting declarations. In JavaScript and TypeScript, [follow a possible field read back to the request](docs/guides/mcp-agents.md#follow-a-client-read-back-to-the-request). On a Python dictionary assignment, [check whether the response schema names the key](docs/guides/mcp-agents.md#check-a-response-key-before-deleting-it). If you only know a service or operation, search with `tessera_context`. Its [traffic comparison](docs/guides/mcp-agents.md#compare-request-logs-with-source) checks grouped HTTP log counts against local registrations and can trace a missing route to the Git baseline.
3. **On a clean checkout**, `tessera_history` looks for contract edits, Go JSON changes and missing HTTP registrations. Route checks cover selected commits. Inspect `history.route_search` for coverage. To check a skipped pair, pass an item from `history.unchecked_routes.preflight_arguments` to `tessera_preflight`. If the same invalid spec recurs, look for `partial_hint_count` to find possible changes elsewhere in the file. Pass a returned `head_commit` to `tessera_preflight` or `tessera_review` as `commit`.
4. **For a single operation**, [`tessera_watch`](docs/guides/mcp-agents.md#check-one-operation) takes the producer and operation key. Pass `watch_targets[i]` from `tessera_preflight` or `watch_arguments` from an impact or review result when available. Review and preflight arguments carry the comparison, including any history `commit`. Add an expected unaffected neighbor as `control_operation`. Get the source locations for both, a proposed rule and a message preview. The tool cannot send it.
5. **After editing**, `tessera_review` returns a full paged JSON brief. Read `status`, `coverage` and `unknowns` alongside `gate`. For large changes, use [`breaking_rules`](docs/guides/mcp-agents.md#read-a-large-review) to see counts and inspect an example of each common rule. Page through findings or pass a finding’s `id` as `finding_id` to inspect its evidence. A duplicate OpenAPI path blocks the gate. Check [partial review hints](docs/guides/mcp-agents.md#review-a-file-with-duplicate-paths) for changes elsewhere in the same file.

**Which routes have callers but no matching OpenAPI operation?** Ask
[`tessera_context`](docs/guides/mcp-agents.md#find-gaps-in-http-coverage)
for `{"route_coverage":"unmatched","caller_check":"present"}`. Check
`route_issue` before adding a path. A missing or invalid document can leave
the entire service unverified.

**Before editing an operation**, ask [`tessera_plan`](docs/guides/mcp-agents.md#plan-an-operation-change-before-editing) for the exact callers, possible field reads, test candidates and rollout checks to investigate.

**Separate checkouts or API files?** Repeat `--local` for each input. [Trace across projects](docs/guides/mcp-agents.md#trace-across-projects) with `tessera_preflight`, `tessera_context`, `tessera_impact` and `tessera_plan`. These tools also work on a folder before the first commit. Start a new session with one Git checkout for comparisons.

For shared deployments, use `POST /mcp`. Inspect a service and its current contract before checking a candidate. With a pending proposal, `tessera_get_changeset` accepts `action_only: true`. The result names one next action, its owner when known and what to verify. A stale baseline takes precedence over a request for approval. After publication, pass the contract ID to `tessera_release` to see [the recorded evidence and consumer approvals](docs/concepts/changesets.md#release-evidence). [Agent guide and examples](docs/guides/mcp-agents.md)

## Start with your repository

Run `tessera explore .` in a Git checkout. In **API map → Trace code**, paste a relative path with a line number or try the suggested location. **Copy for agent** includes the request and its evidence. Choose **Follow** on the map, then **Find operation** to inspect the provider. Open **Review changes** or **Recent changes** directly from either map. The comparison covers the repository. Closing the dialog returns you to your trace. Choose **Check HTTP routes** to compare registrations, then **Copy brief for agent** to share the bounded review. **Recent changes** opens past comparisons without switching branches.

The [Airflow walkthrough](docs/getting-started/airflow.md) follows `GET /api/v2/version` from a TypeScript client to its Python handler and response fields.

![Airflow caller, registration and OpenAPI response shown together](docs/assets/airflow-operation.png)

You can also pass several checkouts or individual API files. This offline example uses the fixtures in the Tessera repository.

```sh
tessera explore testdata/storefront testdata/specs/catalog.yaml
```

In **API map → Trace code**, try `storefront/client.ts:2` and follow `GET /books` to `catalog/catalog.yaml`. An agent can repeat the trace with `tessera mcp --local testdata/storefront --local testdata/specs/catalog.yaml`. The local map stays in memory until you press Ctrl+C. Rerun `explore` to rescan the map after edits. [Workspace guide](docs/getting-started/quickstart.md)

## Work from the terminal

```sh
tessera scan . --format json
tessera review --base origin/main --head HEAD --format brief
tessera review --base origin/main --head HEAD --format markdown
tessera review --base origin/main --head HEAD --routes --format json
```

A passing gate can still carry a review finding. For example, an old Go reader can silently discard a renamed JSON key. The brief distinguishes a field-level decoder experiment from an actual call in the base revision. Test both rollout orders with complete messages. Use `--fail-on-wire` to make Go JSON findings and comparison gaps fail CI. [Review semantics and limits](docs/guides/ci-cd.md)

## Try a complete review without a project

```sh
tessera demo
```

Open the printed URL. Select **Review impact**, inspect Billing’s migration plan and record **Migrating**. Choose **Approve** to simulate a completed migration and check the published contract. The demo uses loopback HTTP and in-memory SQLite. Restart it to reset the scenario.

## Architecture

Tessera is one Go binary with an embedded React UI, native contract engines and an optional OTLP receiver. Persistent deployments use SQLite or PostgreSQL. Local review needs only Git and the project files.

## Auto-Discovery

| Evidence | What it can establish |
|---|---|
| Repositories, API specs, generated SDKs | Where a call, handler or operation is defined. SDK support alone cannot establish actual use. |
| Compose and Kubernetes manifests | Which services are configured together and which probes depend on a route. |
| Declared dependencies and `used_fields` | Which operations and fields a consumer says it needs. |
| OpenTelemetry | Which calls were observed and when. Missing traffic can also mean missing instrumentation. |

[Repository sync](docs/guides/git-repo-sync.md) keeps maps current. [Drift checks](docs/concepts/drift-detection.md) surface undocumented traffic, undeclared consumers, potentially stale dependencies and SLO violations.

### Map a Kubernetes application

Preview a rendered chart locally without granting cluster access.

```bash
helm template my-app ./chart --namespace shop | tessera discover k8s --file - -n shop
tessera discover k8s --file manifests.yaml --format json
```

For a deployed application, run `tessera discover k8s --context dev -n shop`. The preview reads your local kubectl context. With `--import` or in the browser, **the server** runs kubectl using its own credentials. See the [discovery guide](docs/guides/docker.md#map-a-kubernetes-application) for permissions and limits.

---

## Protocol-Native Engines

Each engine compares the original protocol and its compatibility rules.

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
| `tessera init` | Inspect a repo (read-only preview) and generate MCP, agent (`--agents`), CI (`--ci`), or Docker (`--docker`) setup | `tessera init .` / `tessera init --ci --agents` |
| `tessera explore` | Start a temporary local browser map | `tessera explore .` |
| `tessera explore` | Combine local projects and API files | `tessera explore ./web ./orders ./catalog.yaml` |
| `tessera watch` | Preview operation alerts using rules from the base commit | `tessera watch --base origin/main --head HEAD --baseline-rules` |
| `tessera scan` | Map local services and dependencies | `tessera scan .` |
| `tessera review` | Review a local diff with caller evidence (`table`, `json`, `brief`, `markdown`) | `tessera review --base origin/main -f markdown` |
| `tessera demo` | Try a pending proposal on loopback | `tessera demo` |
| `tessera serve` | Start HTTP server (`:9440`), OTLP/gRPC (`:4317`), embedded UI, `/v1/traces`, `/mcp`, `/docs` | `tessera serve --addr 127.0.0.1:9440 --otlp-grpc off --db sqlite://./tessera.db` |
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
| `tessera mcp` | Connect an agent over stdio | `tessera mcp --local .` |

---

## Pointing OpenTelemetry at Tessera

For a preview, open **Connect local traces** and copy the settings into the instrumented apps. Use the names on the map as `OTEL_SERVICE_NAME` values. Make a request across services, then check the caller and operation.

A persistent server accepts OTLP/gRPC on port 4317 and OTLP/HTTP at `/v1/traces` on port 9440 by default. [Collector and SDK setup](docs/guides/otel-setup.md)

## Docker & PostgreSQL

See [installation](docs/getting-started/installation.md) for SQLite and Compose, or the [Docker guide](docs/guides/docker.md) for a persistent deployment.

## Configuration

See the [configuration reference](docs/getting-started/configuration.md) for storage, listeners, authentication, telemetry and webhook settings. Configure authentication before exposing a server to a network.

## Documentation

Full documentation lives in [`docs/`](docs/) and at [ashita-ai.github.io/tessera](https://ashita-ai.github.io/tessera):

- [Quickstart](docs/getting-started/quickstart.md) &bull; [Installation](docs/getting-started/installation.md) &bull; [Auto-Discovery](docs/getting-started/auto-discovery.md)
- [Native Contract Engines](docs/concepts/native-contracts.md) &bull; [Atomic ChangeSets](docs/concepts/changesets.md) &bull; [Drift Detection](docs/concepts/drift-detection.md)
- [CI/CD Integration](docs/guides/ci-cd.md) &bull; [OpenTelemetry Setup](docs/guides/otel-setup.md) &bull; [MCP for AI Agents](docs/guides/mcp-agents.md)
- [REST v1 API Reference](docs/api/reference.md)

## License

Apache License 2.0
