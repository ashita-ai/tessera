# Tessera

**Know what might break before you ship.**

Tessera maps service calls across code, API contracts, and live traffic so developers and coding agents can trace consumers, catch breaking changes, and coordinate releases—all from a single static Go binary.

[Quickstart](getting-started/quickstart.md){ .md-button .md-button--primary }
[Install Tessera](getting-started/installation.md){ .md-button }
[Try Interactive Demos](walkthroughs/index.md){ .md-button }

---

## Two Ways to Use Tessera

| Mode | What You Need | What It Gives You |
|---|---|---|
| **Local / Offline Mode** | Just the `tessera` binary + Git | Trace a source line to its handler, OpenAPI/gRPC/GraphQL contract, and callers (`tessera preflight`, `tessera explore .`, `tessera review`, `tessera repair`, `tessera watch`, and local MCP for AI agents). No server, no database, no running app. |
| **Shared Registry Mode** | `tessera serve` + SQLite or PostgreSQL | Persistent cross-repo service topology, live OpenTelemetry trace ingestion, drift & shadow API detection, consumer `used_fields` filtering, atomic ChangeSets, and cryptographic pre-deploy gates. |

Start locally in 60 seconds, then add a shared server only if you need multi-repo coordination or runtime traffic correlation.

---

## Start in 60 Seconds

```sh
# 1. Inspect a repository locally in your browser (in-memory, zero setup)
tessera explore .

# 2. Check tracked edits or trace a specific line from the terminal
tessera preflight
tessera preflight -f text src/api/client.ts:42

# 3. Connect your AI coding agent (Claude Code, Cursor, Antigravity, Codex)
tessera mcp --local . --print-config
```

Want to see a full team approval workflow without any repository? Run `tessera demo`.

---

## Try an Interactive Demo (No Install)

These walkthroughs run completely offline in your browser using outputs captured from the real Tessera binary:

| Scenario | What Happened | Try It |
|---|---|---|
| **Blank storefront titles** | A renamed/omitted JSON field broke a TypeScript client even when HTTP returned 200. | [Bookshop demo](bookshop.html) |
| **Strict reader failure** | An additive optional field passed OpenAPI diff review and broke a strict reader. | [Rolling release demo](release.html) |
| **Silent partial export** | All requests returned 200 with an unchanged spec, yet 3 of 5 orders vanished mid-rollout. | [Missing orders demo](last-page.html) |

---

## Pick Your Next Step

| Goal | Start Here |
|---|---|
| Trace a real open-source codebase | [Apache Airflow walkthrough](getting-started/airflow.md) |
| Connect Claude Code, Cursor, or Codex over MCP | [MCP for AI Agents](guides/mcp-agents.md) & [MCP Tools Reference](reference/mcp-tools.md) |
| Gate pull requests in GitHub Actions (no server) | [CI/CD & PR Gates](guides/ci-cd.md#github-action-no-server-required) |
| Understand protocol-native compatibility rules | [Native Contract Engines](concepts/native-contracts.md) (OpenAPI, gRPC, GraphQL, SLOs) |
| Coordinate breaking changes across teams | [Atomic ChangeSets](concepts/changesets.md) & [Release Governance](guides/release-gates.md) |
| Ingest production OpenTelemetry spans | [OpenTelemetry Setup](guides/otel-setup.md) & [Drift Detection](concepts/drift-detection.md) |
| Deploy a persistent server | [Docker & PostgreSQL](guides/docker.md) & [Configuration](getting-started/configuration.md) |
| Look up CLI commands or REST endpoints | [CLI Reference](reference/cli.md) & [REST v1 API Reference](api/reference.md) |
