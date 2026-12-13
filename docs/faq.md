# Frequently Asked Questions

## General

### How is Tessera v2 different from a generic schema registry?

Traditional schema registries (like Confluent Schema Registry or Apicurio) focus on single-topic message schemas in isolation. They don't know **which services actually call which endpoints in production**, don't coordinate multi-interface PRs atomically, and don't track operational SLO guarantees.

Tessera v2 combines:

1. **Live Service Topology** via an embedded OpenTelemetry OTLP gRPC/HTTP receiver and Git repo scanner.
2. **Protocol-Native Diff Engines** for OpenAPI 3.x, gRPC/Protobuf (`protocompile`), GraphQL (`gqlparser`), and SLO guarantees — never lossy JSON Schema flattening.
3. **Consumer-Aware Atomic ChangeSets** with `used_fields` filtering so breaking changes only block affected consumers.

### Why is Tessera v2 written in Go as a single binary?

Shipping a single static Go binary (`CGO_ENABLED=0`, ~24 MB) with an embedded React + D3 UI (`go:embed`) and embedded pure-Go SQLite (`modernc.org/sqlite`) means:

- Zero runtime dependencies — run `tessera serve --seed-demo` in seconds on any laptop or CI runner.
- Native, battle-tested protocol compilers in-process (`bufbuild/protocompile`, `vektah/gqlparser/v2`, official OpenTelemetry OTLP proto definitions).
- Tiny container images (~25–30 MB) with low memory overhead when ingesting high-volume OTLP traces.

---

## Discovery & OpenTelemetry

### Do I have to register every service and dependency manually?

No. Point your OpenTelemetry Collector (or SDK) at Tessera (`:4317` gRPC or `:9440/v1/traces` HTTP) and connect your Git repositories via `/api/v1/repos`. Tessera automatically discovers services, correlates `CLIENT → SERVER` edges with call counts and p50/p95/p99 latencies, parses `tessera.yaml`, `docker-compose.yml`, Kubernetes manifests, OpenAPI/`.proto`/`.graphql` specs, and assigns team ownership from `CODEOWNERS`.

### Does Tessera replace my tracing backend (Jaeger, Tempo, Honeycomb, Datadog)?

No. Tessera does not store raw trace payloads for debugging individual requests. It extracts lightweight `consumer -> producer -> operation` dependency edges and latency/error aggregates, then discards the raw spans. Tee your OTel Collector's `traces` pipeline to both your primary APM and `otlp/tessera`.

### What happens if an endpoint receives live traffic but isn't in my OpenAPI spec?

Tessera flags it as a `shadow_operation` in `GET /api/v1/topology/drift` (and in the Drift tab of the UI) along with its live call count and p99 latency.

### What is a "zombie operation"?

An operation declared in an active contract that has received **zero observed OTLP traffic** for longer than `TESSERA_ZOMBIE_DAYS` (default `30` days) on an instrumented service. Zombie operations are safe candidates for deprecation and deletion.

---

## Contracts & ChangeSets

### Why does Tessera not need `protoc` to diff `.proto` files?

Tessera embeds `bufbuild/protocompile` directly in the Go binary with standard Google well-known imports built in. It compiles `.proto` source directly into `protoreflect.FileDescriptor` trees in memory.

### How does Tessera prevent false-positive PR blocks when removing an unused field?

Consumers can declare `used_fields` on a dependency edge (in `tessera.yaml` or `POST /api/v1/dependencies`). When a breaking response field removal does not touch any of a consumer's declared `used_fields` (or their parent objects), Tessera excludes that consumer from blocking the ChangeSet. Operation removals, auth tightening, SLO regressions, and new required request fields still block because they affect every caller.

### Can an admin bypass a pending ChangeSet during an incident?

Yes. Use `POST /api/v1/changesets/{id}/force-publish` (or `tessera publish --force --force-reason "..."`). A written reason is required, recorded in the append-only audit log (`GET /api/v1/audit`), and broadcast via Slack/webhooks to every affected team.

---

## Storage & Deployment

### Should I use SQLite or PostgreSQL?

- **SQLite** (`sqlite://./tessera.db` or `sqlite://:memory:`) is ideal for local development, CI testing, demos, and single-instance deployments with zero external infrastructure.
- **PostgreSQL** (`DATABASE_URL=postgres://...`) is recommended for production deployments with multiple replicas or high OTLP span ingestion rates.

Both dialects run automatic migrations on startup and share the exact same Go `sqlstore` codepath.
