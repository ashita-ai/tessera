# Service Topology

Tessera maintains a live, operation-granular **Service Dependency Graph** unifying three edge sources:

- **`otlp`** — Observed directly in production from OpenTelemetry `CLIENT → SERVER` trace spans.
- **`declared`** — Registered explicitly via `tessera.yaml`, `POST /api/v1/dependencies`, or promoted from an observed edge via `POST /api/v1/discover/promote-edge`.
- **`static`** — Inferred from repository scans (`docker-compose.yml` `depends_on:` and service URLs, Kubernetes manifests).

## Operation Keys Across Protocols

Every dependency edge and observed traffic record can be scoped to `*` (service-wide) or to a canonical operation key:

| Protocol | Operation Key Format | Example |
|---|---|---|
| **OpenAPI / HTTP** | `<METHOD> <route>` | `GET /orders/{id}` |
| **gRPC / Protobuf** | `<package>.<Service>/<Method>` | `orders.v1.OrderService/GetOrder` |
| **GraphQL** | `<RootType>.<field>` | `Query.order`, `Mutation.createOrder` |

When matching live HTTP paths (e.g., `GET /orders/ord_991`) against OpenAPI contract templates (`GET /orders/{id}`), Tessera automatically matches path parameter segments so drift analysis and blast-radius queries stay accurate even if an HTTP router emits concrete paths instead of `http.route`.

## Aggregated Graph View (`GET /api/v1/topology`)

`GraphBuilder.BuildServiceGraph` produces nodes and edges tailored for both the embedded D3 topology explorer and MCP/CLI consumers:

- **Nodes** carry team ownership, service tier, protocols, interface/operation counts, total observed calls/errors, and a `has_pending_breaking` indicator when an open ChangeSet targets the service.
- **Edges** aggregate all operations between a `(consumer, producer)` pair, report `sources` (e.g., `["declared", "otlp"]`), total calls/errors, max p99 latency, and an `undeclared: true` flag whenever live OTLP traffic exists without a corresponding declared dependency.
- **Team filtering** (`?team_id=<id>`) returns the team's owned services **plus their immediate 1-hop upstream and downstream neighbors** so engineers see full context around their team boundary.

## Transitive Blast Radius (`GET /api/v1/topology/blast-radius/{id}`)

Before modifying an endpoint or deprecating a field, you need to know not only who calls your service directly, but **which upstream user-facing services depend on your callers**.

Tessera runs a breadth-first traversal (BFS) downstream from a producer service (up to `depth`, default `5`):

```mermaid
flowchart RL
  ORDERS["orders-api<br/>(source)"]
  CHECKOUT["checkout-svc<br/>depth 1"]
  FULFILL["fulfillment-worker<br/>depth 1"]
  WEB["web-bff<br/>depth 2 (via checkout-svc)"]

  CHECKOUT -->|"GET /orders/{id}"| ORDERS
  FULFILL -->|"orders.v1.OrderService/GetOrder"| ORDERS
  WEB -->|"POST /checkout"| CHECKOUT
```

When you pass `?operation=GET /orders/{id}`, hop 1 follows **only** edges calling that operation (or `*`), while subsequent hops propagate transitively to show every downstream service and owning team in the blast radius:

```bash
curl -s "http://localhost:9440/api/v1/topology/blast-radius/orders-api?operation=GET%20/orders/%7Bid%7D&depth=5" | jq
```

```json
{
  "source_service_id": "svc-orders",
  "source_service_name": "orders-api",
  "operation_filter": "GET /orders/{id}",
  "total_services": 2,
  "total_teams": 2,
  "total_observed_calls": 48210,
  "impacted_services": [
    {
      "service_id": "svc-checkout",
      "service_name": "checkout-svc",
      "owner_team_name": "Commerce Core",
      "depth": 1,
      "via_service_id": "svc-orders",
      "operations": ["GET /orders/{id}"],
      "observed_calls": 31400
    },
    {
      "service_id": "svc-web-bff",
      "service_name": "web-bff",
      "owner_team_name": "Web Experience",
      "depth": 2,
      "via_service_id": "svc-checkout",
      "operations": ["POST /checkout"],
      "observed_calls": 16810
    }
  ]
}
```
