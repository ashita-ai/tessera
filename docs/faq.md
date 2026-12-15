# Frequently Asked Questions

## General

### What should I run first?

[Install Tessera](getting-started/installation.md) and run `tessera explore .` from the project root. Open the printed URL. For a working example, [try a client that will break](getting-started/first-review.md) or run `tessera demo` to see a pending team review.

### Why doesn't a link to the local map work?

The printed address belongs to a temporary process on one machine. Keep its terminal open and use that address on the same machine. A restart can change the port. A URL beginning with `127.0.0.1` in another person's message points at your own computer. Start your own map or ask for the review brief.

### Why does my review say there are no findings?

Check the Git range and the `coverage` object. A plain `tessera review` checks tracked edits against `HEAD`. Add new files to Git before reviewing them. To inspect the last commit, run `tessera review --head HEAD -f brief`. This needs the first parent in the local clone. For a pull request, [choose an explicit base](guides/ci-cd.md#reproduce-a-change-from-git).

### Why does the map still show a route I just edited?

The map shows the initial scan. Restart `explore` to rescan the graph. In a single Git checkout, **Check again** rereads tracked edits and **Trace impact** reads current source. If you started with `--head`, both use that committed snapshot.

### Why does my agent have different tools from the browser?

[Local MCP](guides/mcp-agents.md#connect-a-checkout) uses `tessera mcp --local /absolute/path/to/project` over stdio. It reads a checkout. [Shared MCP](guides/mcp-agents.md#connect-a-shared-tessera-server) reads the server’s map, published contracts and pending reviews. Starting `tessera mcp` without `--local` can create or migrate a database.

## Discovery & OpenTelemetry

### Do I have to register every service and dependency manually?

No. Point your OpenTelemetry Collector (or SDK) at Tessera (`:4317` gRPC or `:9440/v1/traces` HTTP) and connect your Git repositories via `/api/v1/repos`. Tessera automatically discovers services, correlates `CLIENT → SERVER` edges with call counts and p50/p95/p99 latencies, parses `tessera.yaml`, `docker-compose.yml`, Kubernetes manifests, OpenAPI/`.proto`/`.graphql` specs, and assigns team ownership from `CODEOWNERS`.

### Does Tessera replace my tracing backend (Jaeger, Tempo, Honeycomb, Datadog)?

No. Tessera does not store raw trace payloads for debugging individual requests. It extracts lightweight `consumer -> producer -> operation` dependency edges and latency/error aggregates, then discards the raw spans. Tee your OTel Collector's `traces` pipeline to both your primary APM and `otlp/tessera`.

### What happens if an endpoint receives live traffic but isn't in my OpenAPI spec?

Tessera flags it as a `shadow_operation` in `GET /api/v1/topology/drift` (and in the Drift tab of the UI) along with its live call count and p99 latency.

### What is a "zombie operation"?

An operation declared in an active contract that has received **zero observed OTLP traffic** for longer than `TESSERA_ZOMBIE_DAYS` (default `30` days) on an instrumented service. The [drift check](concepts/drift-detection.md) requires observations spanning the window. Verify sampling, occasional callers and external consumers before deprecating anything.

---

## Contracts & ChangeSets

### Why does Tessera not need `protoc` to diff `.proto` files?

Tessera embeds `bufbuild/protocompile` directly in the Go binary with standard Google well-known imports built in. It compiles `.proto` source directly into `protoreflect.FileDescriptor` trees in memory.

### How does Tessera prevent false-positive PR blocks when removing an unused field?

Consumers can declare `used_fields` on a dependency edge (in `tessera.yaml` or `POST /api/v1/dependencies`). When a breaking response field removal does not touch any of a consumer's declared `used_fields` (or their parent objects), Tessera excludes that consumer from blocking the ChangeSet. Operation removals, auth tightening, SLO regressions, and new required request fields still block because they affect every caller.

### Can an admin bypass a pending ChangeSet during an incident?

An administrator can [force publication](concepts/changesets.md#admin-escape-hatch-force-publish) of an eligible pending ChangeSet with a written reason. The audit log records the actor and reason. A stale or invalid draft still requires correction. A new `tessera publish --force` submission is a separate operation.

---

## Storage & Deployment

### Should I use SQLite or PostgreSQL?

- **SQLite** (`sqlite://./tessera.db` or `sqlite://:memory:`) is ideal for local development, CI testing, demos, and single-instance deployments with zero external infrastructure.
- **PostgreSQL** (`DATABASE_URL=postgres://...`) is recommended for production deployments with multiple replicas or high OTLP span ingestion rates.

Both dialects run automatic migrations on startup and share the exact same Go `sqlstore` codepath.
