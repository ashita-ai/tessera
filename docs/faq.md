# Frequently Asked Questions

## General

### What should I run first?

[Install Tessera](getting-started/installation.md) and run `tessera explore .` from the project root. Open the printed URL. For a working example, [try a client that will break](getting-started/first-review.md) or run `tessera demo` to see a pending team review.

### Why doesn't a link to the local map work?

The printed address belongs to a temporary process on one machine. Keep its terminal open and use that address on the same machine. A restart can change the port. A URL beginning with `127.0.0.1` in another person's message points at your own computer. Start your own map or ask for the review brief.

### Why does my review say there are no findings?

Check the Git range and the `coverage` object. A plain `tessera review` checks tracked edits against `HEAD`. Add new files to Git before reviewing them. To inspect the last commit, run `tessera review --head HEAD -f brief`. This needs the first parent in the local clone. For a pull request, [choose an explicit base](guides/ci-cd.md#local-git-review-no-server-required).

### Why does the map still show a route I just edited?

The map shows the initial scan. Restart `explore` to rescan the graph. In a single Git checkout, **Check again** rereads tracked edits and **Trace impact** reads current source. If you started with `--head`, both use that committed snapshot.

### Why does my agent have different tools from the browser?

[Local MCP](guides/mcp-agents.md#1-quick-setup-local-mode) uses `tessera mcp --local /absolute/path/to/project` over stdio. It reads a checkout. [Shared MCP](guides/mcp-agents.md#4-connect-a-shared-tessera-server) reads the server’s map, published contracts and pending reviews. Starting `tessera mcp` without `--local` can create or migrate a database.

## Discovery & OpenTelemetry

### Do I have to register every service and dependency manually?

No. Point your OpenTelemetry Collector (or SDK) at Tessera (`:4317` gRPC or `:9440/v1/traces` HTTP) and connect your Git repositories via `/api/v1/repos`. Tessera automatically discovers services, correlates `CLIENT → SERVER` edges with call counts and p50/p95/p99 latencies, parses `tessera.yaml`, `docker-compose.yml`, Kubernetes manifests, OpenAPI/`.proto`/`.graphql` specs, and assigns team ownership from `CODEOWNERS`.

### Does Tessera replace my tracing backend (Jaeger, Tempo, Honeycomb, Datadog)?

No. Tessera stores operation and dependency aggregates. Keep your tracing
backend to debug individual requests. [Send a copy of the spans](guides/otel-setup.md#connect-a-collector)
to Tessera if you also want to check which contract operations receive traffic.

### Why does the map show a request while my agent sees an unknown operation?

The map can show the route reported by a trace. The agent's service
inspection needs an active contract to resolve it to an operation.
[Follow a single call](guides/otel-setup.md#follow-one-call-into-an-empty-registry)
before and after publication. A wildcard in a static scan or an observation
cannot establish field usage.

### What happens if an endpoint receives live traffic but isn't in my OpenAPI spec?

Tessera flags it as a `shadow_operation` in `GET /api/v1/topology/drift` (and in the Drift tab of the UI) along with its live call count and p99 latency.

### What is a "zombie operation"?

An operation declared in an active contract that has received **zero observed OTLP traffic** for longer than `TESSERA_ZOMBIE_DAYS` (default `30` days) on an instrumented service. The [drift check](concepts/drift-detection.md) requires observations spanning the window. Verify sampling, occasional callers and external consumers before deprecating anything.

---

## Contracts & ChangeSets

### Why does Tessera not need `protoc` to diff `.proto` files?

Tessera embeds `bufbuild/protocompile` directly in the Go binary with standard Google well-known imports built in. It compiles `.proto` source directly into `protoreflect.FileDescriptor` trees in memory.

### How does Tessera prevent false-positive PR blocks when removing an unused field?

A verified `used_fields` declaration can exclude an unrelated response
change for that dependency. The baseline must recognize the declared
fields. Other applicable breaks and explicit consumer conditions can still
require approval. Inspect the [release evidence](concepts/changesets.md#release-evidence)
to see which exclusion was actually applied.

### Why did a compatible change open a review?

A consumer can [require a test or review](concepts/changesets.md#consumer-release-conditions)
even for an additive change. An explicit build review can also apply those
conditions to an unchanged spec. Look for the exact consumer, condition,
interface and operation before proposing a fix.

### Can I take back an approval?

Check the live proposal first. A final `approved` response can publish
immediately. While the review remains pending, replace your own response
with `blocked` using the current response ID. Use `ready` to reserve a
separate producer decision. After publication, investigate the live
deployment decision and use a new review for further changes.
[Try withdrawing readiness](getting-started/missing-orders.md).

### Does a verified receipt mean the release can ship now?

It establishes what the registry recorded at publication. A new consumer
or changed deployment baseline can still stop rollout. [Verify a saved
report](guides/verify-receipt.md), then check the
[live deployment gate](guides/release-gates.md#6-live-pre-deployment-gate-release-gate).

### Can an admin bypass a pending ChangeSet during an incident?

An administrator can [force publication](concepts/changesets.md#admin-escape-hatch-force-publish) of an eligible pending ChangeSet with a written reason. The audit log records the actor and reason. A stale or invalid draft still requires correction. A new `tessera publish --force` submission is a separate operation.

---

## Storage & Deployment

### Should I use SQLite or PostgreSQL?

- **SQLite** (`sqlite://./tessera.db` or `sqlite://:memory:`) is ideal for local development, CI testing, demos, and single-instance deployments with zero external infrastructure.
- **PostgreSQL** (`DATABASE_URL=postgres://...`) is recommended for production deployments with multiple replicas or high OTLP span ingestion rates.

Both dialects run automatic migrations on startup and share the exact same Go `sqlstore` codepath.
