<p align="center">
  <img src="assets/logo.png" alt="Tessera" width="200">
</p>

<h3 align="center">What might break if I ship this change?</h3>

<p align="center">
  <a href="#60-second-quickstart">Quickstart</a> &bull;
  <a href="#mcp-for-ai-agents">MCP for Agents</a> &bull;
  <a href="#github-action-no-server-required">GitHub Action</a> &bull;
  <a href="docs/walkthroughs/index.md">Walkthroughs</a> &bull;
  <a href="https://ashita.ai/tessera">Documentation</a>
</p>

**Tessera maps service calls across code, API contracts, and live traffic so developers and coding agents can catch breaking changes before they ship.**

It ships as **one static Go binary** with an embedded React + D3 UI, native OpenAPI / gRPC / GraphQL / SLO engines, an embedded MCP server, and an optional OpenTelemetry receiver.

- **Start locally with zero setup** — Trace any line of code to its handler, contract, and callers, review Git diffs, or connect an AI coding agent over stdio MCP. No server, database, or running app required.
- **Scale to a shared registry** — Run `tessera serve` (SQLite or PostgreSQL) to track cross-repo consumers, ingest OTLP traces, detect shadow/zombie APIs, and coordinate breaking changes with atomic ChangeSets and signed release gates.

Suppose `orders-api` drops `currency` from `GET /orders/{id}`. Checkout declares that it only reads `id` and `status`, while Billing reads `currency`. Tessera filters out the false-positive block on Checkout and gives Billing a specific migration step and test to run before approving.

![Tessera asks Payments to verify Billing against a response without currency and shows the surrounding services](docs/assets/review.png)

---

## Try It in Your Browser (No Install)

These interactive walkthroughs run offline in your browser using real outputs captured from the Tessera binary:

| What did the first check miss? | Interactive demo |
| --- | --- |
| All requests returned 200, but 3 of 5 orders went missing mid-rollout. | [Missing orders](https://ashita.ai/tessera/last-page.html) &bull; [Run locally](docs/getting-started/missing-orders.md) |
| A renamed or omitted JSON field left a storefront with blank titles. | [Bookshop trace](https://ashita.ai/tessera/bookshop.html) &bull; [Run locally](docs/getting-started/first-review.md) |
| An optional field passed OpenAPI review and broke a strict reader. | [Rolling release](https://ashita.ai/tessera/release.html) &bull; [Release gates](docs/guides/release-gates.md) |

---

## 60-Second Quickstart

[Install Tessera](docs/getting-started/installation.md) or build from source (requires Go 1.26+, Node.js 22+, and Make):

```sh
make install
export PATH="$HOME/.local/bin:$PATH"

# In any repository you want to inspect:
cd /path/to/project
tessera explore .                  # Interactive local service & API map in your browser
tessera preflight                  # Review tracked edits or recent breaking commits
tessera preflight -f text src/api.ts:42   # Trace one line to its handler, contract & callers
```

Want a guided example without using your own repo?
- Run `tessera demo` to walk through a full team approval flow on loopback (in-memory SQLite).
- Follow the [Bookshop walkthrough](docs/getting-started/first-review.md) or [Apache Airflow walkthrough](docs/getting-started/airflow.md).

![Airflow caller, registration and OpenAPI response shown together](docs/assets/airflow-operation.png)

| Common question | Command |
|---|---|
| Who could break if I edit this line? | `tessera preflight -f text file:line` |
| What changed in my working tree? | `tessera review -f brief` (stage new files first) |
| What changed in the latest commit? | `tessera review --head HEAD -f brief` |
| Would this commit pass a contract freeze? | `tessera review --freeze --head HEAD -f brief` |
| How do I prioritize fixes and rollout order? | `tessera repair -f text` |
| How do I preview across multiple repos or specs? | `tessera explore ./storefront ./catalog.yaml` |

---

## MCP for AI Agents

Give Claude Code, Cursor, Antigravity, or Codex read-only access to trace calls, plan edits, and review diffs before asking a human for a decision.

```sh
# Fixed project checkout (prints ready-to-paste mcpServers JSON)
tessera mcp --local . --print-config

# Or auto-follow whichever Git worktree the client launches in
tessera mcp --git-root --print-config

# Or inspect a repo and generate MCP + AGENTS.md + CI config together
tessera init . --agents --ci
```

Try asking your agent:

> Trace this request from the caller to the handler. Show what the reader expects, the smallest test that would disprove a break, and anything the static scan could not verify.

- **8 local tools (`stdio`)**: `tessera_preflight`, `tessera_impact`, `tessera_context`, `tessera_plan`, `tessera_review`, `tessera_repair`, `tessera_history`, `tessera_watch`.
- **9 shared registry tools (`POST /mcp`)**: `tessera_service_map`, `tessera_inspect_service`, `tessera_preview_operation`, `tessera_blast_radius`, `tessera_check_contract`, `tessera_drift_report`, `tessera_pending_changesets`, `tessera_get_changeset`, `tessera_release`.

See the [MCP Agent Guide](docs/guides/mcp-agents.md) and [MCP Tools Reference](docs/reference/mcp-tools.md).

---

## GitHub Action (No Server Required)

Add `ashita-ai/tessera@v2` to post a single sticky PR comment with breaking changes, missing HTTP routes, and callers—no server or secrets required:

```yaml
- uses: actions/checkout@v4
  with:
    fetch-depth: 0
- uses: ashita-ai/tessera@v2
```

See [CI/CD & PR Gates](docs/guides/ci-cd.md) for operation watches (`tessera watch`), contract freezes, and server-backed publishing.

---

## Protocol-Native Contract Engines

Tessera diffs each protocol natively instead of flattening schemas into lossy JSON Schema:

| Protocol | Engine | What It Catches |
|---|---|---|
| **OpenAPI 3.0 / 3.1 / Swagger 2.0** | Native `$ref` resolver + directional variance | Contravariant request tightening (new required params/fields, narrowed types/bounds, added auth) vs. covariant response regressions (removed fields, widened types, non-null &rarr; nullable, removed `2xx` statuses). |
| **gRPC / Protobuf** | `bufbuild/protocompile` (no `protoc` required) | Wire tag renumbering/reuse, incompatible wire encodings (`int64` &rarr; `sint64`/`fixed64`), unary/streaming flips, `oneof`/cardinality changes, package renames, enum removals. |
| **GraphQL SDL** | `vektah/gqlparser/v2` AST differ | Removed types/fields/args/enum values, covariant output nullability breaks (`String!` &rarr; `String`), contravariant input tightening (`String` &rarr; `String!`), required args without defaults. |
| **Operational / SLO** | Native guarantee differ | Relaxed `latency_p99_ms` / `max_error_rate_pct`, lowered `availability_pct`, tightened `rate_limit_rps`, changed `auth_scheme`, removed `idempotent` guarantee, shortened `deprecation_days`. |

---

## Shared Registry: Discovery, Drift & Atomic ChangeSets

When deployed as a persistent server (`tessera serve` with SQLite or PostgreSQL):

- **Three-layer discovery**: Scans Git repos (`tessera.yaml`, Docker Compose, Kubernetes manifests, OpenAPI/`.proto`/`.graphql`, `CODEOWNERS`), maps Kubernetes via Helm/kubectl (`tessera discover k8s`), and ingests live OpenTelemetry traces over OTLP/gRPC (`:4317`) and OTLP/HTTP (`/v1/traces`).
- **Drift & shadow API detection**: Flags undocumented `shadow_operation` traffic, `zombie_operation` endpoints, `undeclared_consumer` callers, `stale_dependency` edges, and live `slo_breach` alerts.
- **Consumer-aware atomic ChangeSets**: Groups all modified interfaces of a service into one atomic ChangeSet, filters out false-positive blocks via consumer `used_fields`, protects against stale baselines (`changeset rebase` / `refresh`), supports per-consumer acknowledgments (`approved`, `ready`, `migrating`, `blocked`), HMAC-SHA256 webhooks, Slack alerts, and [signed Ed25519 release gates](docs/guides/release-gates.md).

---

## CLI Summary

| Group | Commands |
|---|---|
| **Local & Offline** | `init`, `preflight`, `explore`, `review`, `repair`, `watch`, `scan`, `diff`, `mcp`, `demo`, `usage` |
| **Infrastructure Discovery** | `discover` (`docker`, `k8s`), `map` |
| **Shared Registry & Governance** | `serve`, `check`, `publish`, `changeset` (`list`, `inbox`, `show`, `ack`, `finalize`, `refresh`, `rebase`, `withdraw`), `dependency` (`list`, `declare`, `condition`, `inspect`), `release` (`show`, `attest`, `verify-check`, `policy`, `plan`, `verify`, `gate`, `rollout`) |

See the complete [CLI Reference](docs/reference/cli.md) and [REST v1 API Reference](docs/api/reference.md).

---

## Documentation

Full documentation lives in [`docs/`](docs/) and at [**ashita.ai/tessera**](https://ashita.ai/tessera):

- **Getting Started**: [Installation](docs/getting-started/installation.md) &bull; [Quickstart](docs/getting-started/quickstart.md) &bull; [Configuration](docs/getting-started/configuration.md) &bull; [Walkthroughs & Demos](docs/walkthroughs/index.md)
- **Concepts**: [Architecture](docs/concepts/overview.md) &bull; [Service Topology](docs/concepts/service-topology.md) &bull; [Auto-Discovery](docs/getting-started/auto-discovery.md) &bull; [Native Engines](docs/concepts/native-contracts.md) &bull; [Atomic ChangeSets](docs/concepts/changesets.md) &bull; [Drift Detection](docs/concepts/drift-detection.md)
- **Guides**: [MCP for AI Agents](docs/guides/mcp-agents.md) &bull; [CI/CD & PR Gates](docs/guides/ci-cd.md) &bull; [Release Governance](docs/guides/release-gates.md) &bull; [OpenTelemetry](docs/guides/otel-setup.md) &bull; [Kubernetes Discovery](docs/guides/kubernetes.md) &bull; [Docker & PostgreSQL](docs/guides/docker.md)
- **Reference**: [CLI Reference](docs/reference/cli.md) &bull; [MCP Tools](docs/reference/mcp-tools.md) &bull; [Static Analysis Limits](docs/reference/analysis-limits.md) &bull; [REST v1 API](docs/api/reference.md)

## License

Apache License 2.0
