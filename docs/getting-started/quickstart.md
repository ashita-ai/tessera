# Quickstart

Go from zero to a live microservice topology, native contract checks, and drift detection in under 60 seconds.

## 1. Build and Start Tessera

Build the embedded React + D3 UI and the static Go binary, then launch Tessera with an in-memory SQLite database and a realistic seeded microservice graph:

```bash
make all
./bin/tessera serve --db sqlite://:memory: --seed-demo
```

Tessera starts two listeners immediately:

- **HTTP (`:9440`)** — Embedded React + D3 UI (`/`), REST v1 API (`/api/v1/*`), interactive API docs (`/docs`), OpenAPI spec (`/openapi.yaml`), OTLP/HTTP trace receiver (`/v1/traces`), and MCP endpoint (`POST /mcp`).
- **OTLP/gRPC (`:4317`)** — Embedded OpenTelemetry gRPC trace receiver.

Open [http://localhost:9440](http://localhost:9440) in your browser to inspect the seeded demo topology (`orders-api`, `billing-svc`, `checkout-svc`, `web-bff`, and `fulfillment-worker`).

## 2. Inspect the Live Topology from the CLI

```bash
./bin/tessera map --server http://localhost:9440
```

Or query the REST v1 API directly:

```bash
# High-level platform stats
curl -s http://localhost:9440/api/v1/stats | jq

# Full service graph (nodes, protocols, edges, live call counts & p99 latency)
curl -s http://localhost:9440/api/v1/topology | jq

# Transitive blast radius for orders-api
curl -s "http://localhost:9440/api/v1/topology/blast-radius/orders-api?depth=5" | jq
```

## 3. Run a Local Protocol-Native Diff

`tessera diff` works completely offline and auto-detects OpenAPI, Protobuf (`.proto`), and GraphQL (`.graphql`) specs. It exits with code `1` on breaking changes.

Save two revisions of a `.proto` file:

```bash
cat <<'EOF' > /tmp/orders_v1.proto
syntax = "proto3";
package orders.v1;

message Order {
  string order_id = 1;
  int64 total_cents = 2;
}

service OrderService {
  rpc GetOrder(Order) returns (Order);
}
EOF

cat <<'EOF' > /tmp/orders_v2.proto
syntax = "proto3";
package orders.v1;

message Order {
  string order_id = 1;
  sint64 total_cents = 2; // ZigZag encoding breaks binary wire compatibility!
}

service OrderService {
  rpc GetOrder(Order) returns (Order);
}
EOF

./bin/tessera diff /tmp/orders_v1.proto /tmp/orders_v2.proto
```

Tessera compiles both descriptors with `bufbuild/protocompile` (no `protoc` required) and flags `GRPC_FIELD_WIRE_TYPE_CHANGED` (`int64` &rarr; `sint64`).

## 4. Dry-Run a Breaking Change Against Live Consumers

Test a proposed spec against `orders-api`'s active contract and live consumer topology without mutating state:

```bash
cat <<'EOF' > /tmp/orders_proposed.yaml
openapi: 3.0.3
info:
  title: Orders HTTP API
  version: "2.0.0"
paths:
  /orders/{id}:
    get:
      parameters:
        - name: id
          in: path
          required: true
          schema: { type: string }
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                required: [id, customer_id, status]
                properties:
                  id: { type: string }
                  customer_id: { type: string }
                  # total_cents removed!
                  status: { type: string, enum: [pending, paid, shipped] }
EOF

./bin/tessera check \
  --server http://localhost:9440 \
  --service orders-api \
  --interface orders-http \
  --spec /tmp/orders_proposed.yaml \
  --format markdown
```

Because downstream consumers actively call `GET /orders/{id}` and read `total_cents`, Tessera returns `BLOCKED`, prints the impacted downstream services with live call counts, and exits with status `1`.

## 5. Publish and Coordinate an Atomic ChangeSet

When you run `tessera publish` with a breaking change, Tessera opens **one atomic ChangeSet** rather than immediately breaking consumers:

```bash
./bin/tessera publish \
  --server http://localhost:9440 \
  --service orders-api \
  --interface orders-http \
  --spec /tmp/orders_proposed.yaml \
  --title "Remove legacy total_cents field" \
  --ref "PR#412" \
  --actor alice
```

List pending ChangeSets and acknowledge as a downstream consumer service:

```bash
# List pending ChangeSets
curl -s "http://localhost:9440/api/v1/changesets?status=pending" | jq

# Approve as checkout-svc (replace <changeset-id>)
curl -s -X POST "http://localhost:9440/api/v1/changesets/<changeset-id>/acknowledge" \
  -H "Content-Type: application/json" \
  -d '{
    "consumer_service_id": "checkout-svc",
    "response": "approved",
    "actor": "bob",
    "notes": "Migrated to amount_minor_units in PR#889"
  }' | jq
```

Once every blocking consumer service approves, Tessera automatically publishes all contracts in the ChangeSet and notifies subscribed webhooks and Slack channels.

## 6. Inspect Drift & Shadow APIs

Compare published contracts against live OTLP traffic:

```bash
curl -s http://localhost:9440/api/v1/topology/drift | jq
```

You'll see findings for shadow operations, zombie endpoints with zero traffic, undeclared callers, stale dependencies, and live SLO breaches.

---

## Next Steps

- [Auto-Discovery](auto-discovery.md) — Connect real OpenTelemetry traces and Git repositories.
- [Configuration](configuration.md) — Tune ports, PostgreSQL, authentication, and webhooks.
- [CI/CD & PR Gates](../guides/ci-cd.md) — Add `tessera check` to GitHub Actions.
