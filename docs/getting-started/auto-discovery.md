# Auto-Discovery

Start with a repository or [combine local checkouts and API files](quickstart.md#2-combine-separate-repos-or-spec-files) to see where services appear to interact. Add traces to find calls that static analysis missed and compare observed operations with published contracts.

```mermaid
flowchart TB
  L1["Layer 1: Live OTLP Traces<br/>:4317 gRPC &middot; POST /v1/traces"] --> GRAPH["Unified Service Topology<br/>&amp; Contract Graph"]
  L2["Layer 2: Git Repo Sync &amp; Local Scanner<br/>/api/v1/repos &middot; /api/v1/discover/scan"] --> GRAPH
  GRAPH --> L3["Layer 3: Drift &amp; Shadow API Reconciliation<br/>GET /api/v1/topology/drift"]
  L3 -->|"One-Click Promote"| PROMOTE["POST /api/v1/discover/promote-edge<br/>Promote Observed Edge &rarr; Declared"]
```

---

## Layer 1: Live OTLP Trace Receiver

Tessera embeds a native OpenTelemetry trace receiver on **`:4317` (OTLP/gRPC)** and **`POST /v1/traces` (OTLP/HTTP protobuf or JSON)**.

When spans arrive, Tessera automatically:

1. **Identifies the service** from a [matched Kubernetes workload](../guides/kubernetes.md#4-connect-opentelemetry-traces-to-kubernetes-workloads) or `service.name`. New services receive the `auto-discovered` tag and have no owner until a team or repository sync claims them.
2. **Normalizes operations across protocols** using OTel semantic conventions:
   - **OpenAPI / HTTP**: `http.request.method` + `http.route` (falling back to `url.path` / `http.target`) &rarr; `GET /orders/{id}`
   - **gRPC**: `rpc.service` + `rpc.method` &rarr; `orders.v1.OrderService/GetOrder`
   - **GraphQL**: `graphql.operation.type` + `graphql.operation.name` &rarr; `Query.order`
3. **Correlates `CLIENT` &rarr; `SERVER` spans** by `parent_span_id` (and falls back to `peer.service` / `server.address` for uncorrelated client spans) to build directed `consumer -> producer -> operation` dependency edges.
4. **Computes live metrics** per operation and per edge: call count, error count (status error or HTTP `5xx`), and **p50 / p95 / p99 latencies**.

### When traces arrive separately

Tessera matches the trace ID and parent span ID across exports. A client span that already identifies the peer and operation can create a link immediately. If an internal HTTP client reports only a method such as `GET` and a peer, Tessera waits about 15 seconds for a server route. A late or missing server leaves a service-wide dependency (`*`). A full buffer or missing trace ID also triggers this conservative fallback. Graceful shutdown flushes pending peer hints.

Each receiver can hold up to 8,192 pending matches, including at most 4,096 peer hints. A span without a peer can wait up to two minutes for its counterpart. Correlation state lives in memory. A process crash can lose pending spans. If multiple replicas receive traces, route both sides of a trace to the same replica.

### Simulate a call

Use the built-in trace simulator to try discovery before configuring a collector.

```bash
curl -s -X POST http://localhost:9440/api/v1/discover/simulate-trace \
  -H "Content-Type: application/json" \
  -d '{
    "consumer": "checkout-svc",
    "producer": "orders-api",
    "operation": "GET /orders/{id}",
    "calls": 25,
    "latency_ms": 42.5
  }' | jq
```

See the [OpenTelemetry Setup Guide](../guides/otel-setup.md) for Collector, Go, Node.js, and Python SDK wiring.

---

## Layer 2: Git Repository Sync & Local Scanner

OTLP tells you what is talking in production; your Git repositories hold the **contract specs, service ownership, and declared architecture**.

Tessera discovers all of the following automatically from connected Git repositories (via background polling or on-demand sync) and local directories:

| Source File | What Tessera Extracts |
|---|---|
| `tessera.yaml` / `tessera.yml` | Service name, owning team, tier, `otel_service_name`, interface list, SLO guarantees, and explicit `dependencies` (with `used_fields`). |
| `docker-compose.yml` | Service definitions (`services:`), explicit `depends_on:` edges, and cross-service environment URLs (e.g., `ORDERS_API_URL=http://orders-api:8080`). |
| Kubernetes YAML (`Deployment`, `StatefulSet`, `DaemonSet`, `Service`, `ConfigMap`) | Workload names, Service selectors, pod labels, literal destinations and service addresses referenced by source code. |
| OpenAPI 3.0, 3.1, [3.2 subset](../guides/openapi.md) or Swagger 2.0 (`.yaml`, `.yml`, `.json`) | Endpoints, parameters, request and response schemas, status codes, and security requirements. |
| Application code | HTTP registrations in Go, JavaScript, TypeScript, FastAPI, Flask and Spring MVC. A supported client call can identify a specific operation, including a Python `requests` or `httpx` call with a known destination. |
| Protobuf (`.proto`) | Services, RPC methods, streaming modes, messages, wire tags, and enums. |
| GraphQL SDL (`.graphql`, `.graphqls`, `.gql`) | `Query`, `Mutation`, `Subscription` operations, arguments, input types, and object types. |
| `CODEOWNERS` (`.github/CODEOWNERS`, `CODEOWNERS`, `docs/CODEOWNERS`) | Path-to-team ownership mappings so auto-discovered services automatically attach to the right owning team. |

Start with a specific operation on the map. Open the service and search its dependencies by method, path or source filename. A source location shows where the scanner found the relationship. **Operation unknown** means the evidence identifies only the service. A startup dependency in Compose, for example, does not establish an HTTP call.

When a directory contains a standard Compose file defining services, scans skip variants marked `test`, `tests`, `ci` or `e2e` there and in its subdirectories. This keeps test runners and substitute databases out of the default map. A checkout with only a test stack still works.

Repository scans group a Kubernetes Service with its workload when the selector matches exactly one workload in the same directory and namespace. Repeated definitions must agree. An independently declared service keeps its own identity. Look for `service_aliases` in `tessera scan . --format json` or search the scan preview by DNS name.

For checked-in ConfigMaps, Tessera looks for both an imported address and code reading its key. Importing a shared ConfigMap alone creates no calls. The scanner keeps service destinations and source locations, discarding credentials and URL paths. It does not fetch ConfigMaps or Secrets from a cluster.

For a chart or multiple deployment variants, [map the rendered application](../guides/kubernetes.md) to resolve selectors across the complete set of resources. Use OpenTelemetry to confirm actual traffic.

### Check HTTP routes against OpenAPI

Run `tessera explore .` and open **Contracts**. Select **With source callers**
to focus on routes that have a local client. Compare the source registration
with the producer’s API document.

| Filter | What to check next |
|---|---|
| **Matched** | Confirm the client and handler agree on request fields, status codes and response values. A match checks the method and path only. |
| **Outside OpenAPI** | Check whether the route belongs to the public API. A local preview, private admin route or health alias may be intentionally absent. |
| **Unverified** | Locate the producer’s document, fix validation errors and check for competing declarations or a mount prefix. |

For the same investigation with a [local agent](../reference/mcp-tools.md#tessera_context),
pass the following arguments to `tessera_context`.

```json
{"route_coverage":"unmatched","caller_check":"present"}
```

Read `route_issue` on each result. The combined `unmatched` filter includes
both **Outside OpenAPI** and **Unverified**. If every route has
`NO_OPENAPI_DOCUMENT`, check how the application serves its specification.
For example, a Go service can keep the file beside the handler and include it
in the binary.

```go
package api

import (
    _ "embed"
    "net/http"
)

//go:embed openapi.yaml
var spec []byte

func serveSpec(w http.ResponseWriter, _ *http.Request) {
    w.Header().Set("Content-Type", "application/yaml")
    _, _ = w.Write(spec)
}
```

Place `openapi.yaml` in the same directory, track it in Git and rebuild the
binary. Scanning can now find the file, and later Git reviews can compare
it with a tracked baseline. Git review sees a new file on the first pass.
When moving an existing document out of source code, save the previously
served bytes outside the checkout so the scanner sees just one document.
For a spec at the repository root, run
`tessera diff ../previous.yaml openapi.yaml --mode backward` from that root.

### Connect a Git Repository via API

```bash
# Register a repository for background polling
curl -s -X POST http://localhost:9440/api/v1/repos \
  -H "Content-Type: application/json" \
  -d '{
    "name": "acme-microservices",
    "url": "https://github.com/acme/microservices.git",
    "branch": "main",
    "sync_interval_seconds": 300
  }' | jq

# Trigger an immediate sync
curl -s -X POST http://localhost:9440/api/v1/repos/<repo-id>/sync | jq
```

### Scan a Local Directory

Use the CLI or REST API to scan a local monorepo or service directory:

```bash
# CLI dry-run inspection
tessera map --local .

# Or push a local directory scan into a running Tessera server
curl -s -X POST http://localhost:9440/api/v1/discover/scan \
  -H "Content-Type: application/json" \
  -d '{"path": "/path/to/monorepo"}' | jq
```

See the [Git Repository Sync Guide](../guides/git-repo-sync.md) for authentication tokens, monorepo layouts, and polling intervals.

---

## Layer 3: Drift & Shadow API Reconciliation

Once both contracts (Layer 2) and live OTLP traffic (Layer 1) flow into Tessera, `GET /api/v1/topology/drift` reconciles declared reality against runtime reality:

- **`shadow_operation`** — Live traffic hitting an endpoint not present in any active contract.
- **`zombie_operation`** — Contracted endpoint with zero traffic for `TESSERA_ZOMBIE_DAYS` (verify telemetry coverage and callers before deprecation).
- **`undeclared_consumer`** — Service observed calling a producer in OTLP traces without a declared dependency.
- **`stale_dependency`** — Declared dependency with zero observed traffic.
- **`slo_breach`** — Observed p99 latency or error rate exceeding contracted SLO guarantees.

### Promote an Observed Edge to Declared

When drift reports an `undeclared_consumer` that represents a legitimate integration, promote it to a declared dependency in one API call (or one click in the UI):

```bash
curl -s -X POST http://localhost:9440/api/v1/discover/promote-edge \
  -H "Content-Type: application/json" \
  -d '{
    "consumer_service_id": "fulfillment-worker",
    "producer_service_id": "orders-api",
    "operation_key": "GET /orders/{id}"
  }' | jq
```

Read more in [Drift & Shadow API Detection](../concepts/drift-detection.md).
