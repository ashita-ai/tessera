# Tessera v2

**See who calls an operation and who needs to act when it changes.**

## Start with an agent

[Connect a checkout](guides/mcp-agents.md) using `tessera mcp --local /path/to/project`. Ask which service reads a changed field and how to test it. Without an MCP client, try `tessera review --head HEAD --format brief` in a repository with at least two commits.

## Start with a map

[Install the CLI](getting-started/installation.md) and run `tessera explore .` in your project. Open the printed URL to inspect dependencies and contracts. To try a breaking change with sample data, run `tessera demo` and follow the [review walkthrough](getting-started/quickstart.md#try-a-complete-review-without-a-project).

Try the [Apache Airflow walkthrough](getting-started/airflow.md). The local map identifies a call from `edge3` to `airflow-core`. Follow it to the TypeScript caller, inspect the Python handler and test a change in a copy of the API contract.

![Local Airflow map with a suggested GET /api/v2/version call](assets/airflow-map.png)

---

## Why Tessera v2?

| Capability | How Tessera v2 Works |
|---|---|
| **Zero-Touch Auto-Discovery** | Embedded **OTLP gRPC (`:4317`) & HTTP (`/v1/traces`)** trace receiver correlates `CLIENT → SERVER` spans in real time, while **Git Repo Sync** and local scans parse `tessera.yaml`, `docker-compose.yml`, Kubernetes manifests, API specs, and `CODEOWNERS`. |
| **Protocol-Native Diff Engines** | No lossy JSON Schema flattening. **OpenAPI** enforces request contravariance + response covariance; **gRPC** compiles `.proto` via `protocompile` (wire tags, `int64` vs `sint64`, streaming flips); **GraphQL** diffs real SDL ASTs via `gqlparser`. |
| **Operational SLO Guarantees** | Version and diff `latency_p99_ms`, `latency_p95_ms`, `availability_pct`, `rate_limit_rps`, `auth_scheme`, `idempotent`, `deprecation_days`, and `max_error_rate_pct` — and detect live SLO breaches from OTLP telemetry. |
| **Consumer-Aware Atomic ChangeSets** | One atomic proposal per PR across all modified interfaces of a service. Consumers can declare `used_fields` to narrow the impact of a response change. Publication waits for required approvals, an up-to-date review and identified callers for affected traffic. |
| **Drift & Shadow API Reconciliation** | Continuously compares published contracts against live OTLP traffic to surface **shadow operations**, **zombie operations**, **undeclared consumers**, **stale dependencies**, and **live SLO breaches**. |
| **Single Binary + Dual Storage** | Runs locally on embedded pure-Go **SQLite** (`sqlite://./tessera.db`) and scales on **PostgreSQL** (`postgres://...`), serving the REST v1 API, embedded React + D3 UI, OTLP/HTTP, `/docs`, and MCP on port **`:9440`**. |
| **AI-Agent & MCP Native** | Built-in **MCP server** over stdio (`tessera mcp`) and HTTP (`POST /mcp`) lets Claude Code, Cursor, and Antigravity check blast radius and contract safety before changing code. |

---

## How It Fits Together

```mermaid
flowchart LR
  OTEL["OpenTelemetry Traces<br/>:4317 gRPC &middot; /v1/traces"] --> TESSERA["Tessera v2 Server<br/>:9440"]
  GIT["Git Repos &amp; CI<br/>tessera check / publish"] --> TESSERA
  TESSERA --> UI["Embedded React + D3<br/>Topology Explorer"]
  TESSERA --> CS["Atomic ChangeSets<br/>&amp; Consumer Acks"]
  TESSERA --> HOOKS["Signed Webhooks &amp;<br/>Slack Block Kit"]
  TESSERA --> MCP["MCP Server<br/>stdio &amp; POST /mcp"]
```

---

## Next Steps

- **[Quickstart](getting-started/quickstart.md)** — Launch Tessera with a seeded demo topology on `:9440` in 60 seconds.
- **[Auto-Discovery](getting-started/auto-discovery.md)** — Connect OpenTelemetry traces and Git repositories for zero-touch topology mapping.
- **[Native Contract Engines](concepts/native-contracts.md)** — Understand contravariant vs. covariant OpenAPI diffing, Protobuf wire checks, GraphQL AST rules, and SLO guarantees.
- **[CI/CD & PR Gates](guides/ci-cd.md)** — Gate pull requests with `tessera check` and automated PR impact comments.
- **[MCP for AI Agents](guides/mcp-agents.md)** — Give your coding agents live blast-radius and contract awareness.
- **[REST v1 API Reference](api/reference.md)** — Explore every endpoint with copy-pasteable `curl` examples (or open `/docs` on a running server).
