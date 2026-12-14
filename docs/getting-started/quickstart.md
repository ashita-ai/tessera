# Quickstart

### Start with your repository

[Install a binary for your platform](installation.md) or run `make build` and `export PATH="$PWD/bin:$PATH"` from a Tessera source checkout. The UI is already embedded. In the project you want to map, run one command.

```bash
tessera explore .
```

Open the printed URL. If there’s a **Follow** link, try it. The caller’s dependency list opens with one operation selected. Select **Find operation** to inspect the provider’s handler and response fields. When Tessera finds a registration without a matching contract, it shows the source location separately.

If there’s no suggested call, open **View scan report** to see the source files, service names and warnings behind the map. An unknown operation means the scan found a dependency without enough evidence to name an operation. [Try the same flow with Apache Airflow](airflow.md) for a known example.

The server chooses a free loopback port and stores this session in memory. It leaves your checkout and configured database untouched. Press Ctrl+C to discard the session.

In a Git checkout, choose **Review changes** to compare tracked contract edits with `HEAD`. Stage new files first. To include commits on your branch, start with `tessera explore . --base origin/main`. After fixing an issue, choose **Check again**. Reviews read the working tree and leave the initial map and incoming traces untouched.

For a rendered Kubernetes chart, try `helm template shop ./chart | tessera explore --k8s - -n shop`. This previews the workloads locally without contacting a cluster.

### Work from the terminal

```bash
tessera scan .
tessera review --base HEAD
```

**Scan** lists services, owners, routes and inferred dependencies. It works on a local directory without a server or manifest. Inferred routes are a starting point. Check them against your real API.

**Review** compares tracked contract files in the working tree with a local Git commit. Stage new files first. Use `--base origin/main` to include committed branch changes or `--format json` for CI. Each breaking change comes with a migration suggestion. A nonzero exit means a break or a check failure. This offline review checks OpenAPI and GraphQL schemas as well as Protobuf services and their local imports.

Add `--callers` to find possible HTTP and gRPC callers of breaking operations. Try `tessera review --base origin/main --callers` from the repository root. Source locations refer to the base commit, so the report can still point to calls you have removed on your branch. Check other repositories and live traffic for callers outside the scan.

If you changed a handler without editing its contract, choose **Check HTTP routes** inside the review or run `tessera review --routes`. Tessera looks for registrations that disappeared from tracked source, with the previous handler location and any matching callers. Verify these findings before removing a route from a published contract.

To check an edit against a local baseline, run `tessera explore . --port 9440` **before** changing the spec. Leave it running and edit the spec in another terminal. Run `tessera check --server http://127.0.0.1:9440 --require-baseline --service NAME --interface INTERFACE --spec PATH` using the names from the scan. This checks against the in-memory contracts and available consumer evidence.

### Try a complete review without a project

```bash
tessera demo
```

1. Open [ChangeSets](http://127.0.0.1:9440/changesets) and select **Drop currency field & retire legacy-export**.
2. Open Billing’s migration plan and copy the verification steps. Billing reads `currency`. Checkout uses the same endpoint and only reads `id`, `status` and `total_cents`.
3. Enter a migration plan, then select **Migrating** to save it. Review the saved response. Select **Approve** to simulate a completed migration. Check the published version and the [audit log](http://127.0.0.1:9440/audit).

You can also follow the review in a second terminal. Run `tessera changeset list --query currency`, then paste the `show` command printed below the results. The plan explains which caller to update and what to test before approving.

The demo uses an in-memory database, sample traffic and loopback HTTP. Stop it with Ctrl+C and run it again to reset. For a collector integration, use `tessera serve --db sqlite://:memory: --seed-demo` to also start OTLP gRPC on port 4317.

## Explore the demo further

Restart the demo for a fresh baseline. Run the commands below from the source checkout in a second terminal.

### Inspect the Live Topology from the CLI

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

### Run a Local Protocol-Native Diff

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

### Dry-Run a Breaking Change Against Live Consumers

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

### Publish and Coordinate an Atomic ChangeSet

Submit the same draft for consumer review. A single `--spec` update retains the current operational guarantees. To edit them, use a manifest.

```bash
./bin/tessera publish \
  --server http://localhost:9440 \
  --service orders-api \
  --interface orders-http \
  --spec /tmp/orders_proposed.yaml \
  --title "Remove legacy total_cents field" \
  --ref "PR#413" \
  --actor alice
```

Set `ID` to the ID printed by `publish`. Inspect the steps for each service before acknowledging on its behalf. In the demo, simulate an ongoing migration and then a successful client test.

```bash
./bin/tessera changeset list --query total_cents
./bin/tessera changeset show "$ID"
./bin/tessera changeset ack "$ID" --consumer checkout-svc --response migrating --notes "Updating the response decoder"
./bin/tessera changeset ack "$ID" --consumer checkout-svc --response approved --notes "Tested without total_cents"
./bin/tessera changeset show "$ID"
```

In CI, add `--format json` to the publish command to read `.changeset.id` from a proposed change. [Handle a stalled review](../concepts/changesets.md#when-a-review-stalls) if Tessera reports a conflict.

Once every blocking consumer service approves and there are no traffic coverage gaps, Tessera automatically publishes all contracts in the ChangeSet and notifies subscribed webhooks and Slack channels.

### Inspect Drift & Shadow APIs

Compare published contracts against live OTLP traffic:

```bash
curl -s http://localhost:9440/api/v1/topology/drift | jq
```

The demo includes shadow operations, undeclared callers and an SLO breach. Inactivity findings require telemetry covering the configured observation window.

---

## Next Steps

- [Auto-Discovery](auto-discovery.md) — Connect real OpenTelemetry traces and Git repositories.
- [Configuration](configuration.md) — Tune ports, PostgreSQL, authentication, and webhooks.
- [CI/CD & PR Gates](../guides/ci-cd.md) — Add `tessera check` to GitHub Actions.
