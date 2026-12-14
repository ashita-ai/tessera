# gRPC & Protobuf Contracts Guide

Tessera v2 compiles `.proto` files directly in Go using [`bufbuild/protocompile`](https://github.com/bufbuild/protocompile) with standard Google well-known imports included out of the box. You do **not** need `protoc` installed on developer machines, CI runners, or the Tessera server.

## 1. Define a gRPC Interface in `tessera.yaml`

A single service can expose both HTTP (OpenAPI) and gRPC (`.proto`) interfaces — Tessera coordinates changes across both in **one atomic ChangeSet**:

```yaml
service: orders-api
team: commerce
tier: critical
otel_service_name: orders-api

interfaces:
  - name: orders-grpc
    protocol: grpc
    spec: proto/orders/v1/orders.proto
    compatibility_mode: backward
    guarantees:
      latency_p99_ms: 40
      availability_pct: 99.99
      auth_scheme: mtls
```

## 2. Example Protobuf Contract

```protobuf
syntax = "proto3";
package orders.v1;

import "google/protobuf/timestamp.proto";

enum OrderStatus {
  ORDER_STATUS_UNSPECIFIED = 0;
  ORDER_STATUS_PENDING = 1;
  ORDER_STATUS_PAID = 2;
  ORDER_STATUS_SHIPPED = 3;
}

message GetOrderRequest {
  string order_id = 1;
}

message Order {
  string order_id = 1;
  string customer_id = 2;
  int64 total_cents = 3;
  string currency = 4;
  OrderStatus status = 5;
  google.protobuf.Timestamp created_at = 6;
}

service OrderService {
  rpc GetOrder(GetOrderRequest) returns (Order);
}
```

Tessera extracts canonical operation keys in the form `<package>.<Service>/<Method>` — here, `orders.v1.OrderService/GetOrder` — which match OpenTelemetry gRPC span attributes (`rpc.service` + `rpc.method`) automatically.

### Share messages across files

Keep the service declaration in `orders.proto` and put its request and response types in `messages.proto`. For example, this service uses an imported response.

```protobuf
syntax = "proto3";
package shop;
import "messages.proto";
message Lookup { string id = 1; }
service Orders { rpc Find(Lookup) returns (Order); }
```

Save this second file as `messages.proto` in the same directory.

```protobuf
syntax = "proto3";
package shop;
message Order { string id = 1; string currency = 2; }
```

Run `tessera scan .` from your repository root. After committing both files, remove `currency` from the message and run `tessera review`. The report includes the affected service even if you only edited the imported file. Stage newly added files so Git can include them. A single edit can affect multiple contracts.

- Local review follows tracked imports independently in each revision. For `tessera diff old/orders.proto new/orders.proto`, put each version's dependencies under its own directory. For `check` and `publish`, run the command from your project root.
- Discovery checks repository-relative imports and sibling filenames. Qualified imports can resolve through a unique matching directory. Missing imports, cycles, unsafe paths and ambiguous matches produce diagnostics. Resolution is offline. Keep third-party definitions in the repository unless they are built-in Google or gateway descriptors.
- When a project defines services, type-only files travel with the RPCs that use them. To publish a separate message contract, name it explicitly in `tessera.yaml`. A missing import in a type-only file still appears in the scan findings.
- Tessera stores the root and its transitive imports together. The contract stays usable when the source checkout changes. Bundles have a limit of 128 files and 8 MiB encoded. The contract viewer can display, copy or edit individual sources. Use the CLI to assemble a new bundle from disk.
- A change to a shared message reports the RPCs that depend on it. Field-level filtering applies only when the field path is unambiguous and a narrower review is safe.

## 3. Run Local Wire-Compatibility Diffs

```bash
tessera diff proto/v1/orders.proto proto/v2/orders.proto
```

### Wire-Level Bugs Tessera Catches

1. **Tag Renumbering (`GRPC_FIELD_NUMBER_CHANGED`)** — Keeping field name `total_cents` while changing `= 3` to `= 4` silently corrupts binary payloads in production.
2. **Tag Reuse (`GRPC_FIELD_NUMBER_REUSED`)** — Removing `currency = 4` and assigning `string locale = 4` causes older clients to decode `currency` bytes into `locale`.
3. **Incompatible Wire Encoding (`GRPC_FIELD_WIRE_TYPE_CHANGED`)** — Changing `int64` to `sint64` (ZigZag varint) or `fixed64` (64-bit fixed) breaks binary decoding even though both look like "64-bit integers" in JSON Schema!
4. **Streaming Mode Flips (`GRPC_STREAMING_CHANGED`)** — Switching an RPC between `UNARY`, `CLIENT_STREAM`, `SERVER_STREAM`, and `BIDI_STREAM`.
5. **Cardinality & `oneof` Changes (`GRPC_FIELD_CARDINALITY_CHANGED`, `GRPC_FIELD_ONEOF_CHANGED`)** — Converting singular &harr; `repeated` / `map` or moving fields into/out of a `oneof`.
6. **Package & Method Renames (`GRPC_PACKAGE_CHANGED`, `GRPC_SERVICE_REMOVED`, `GRPC_METHOD_REMOVED`)** — Renaming `package orders.v1` to `orders.v2` changes the HTTP/2 path `/orders.v1.OrderService/GetOrder`.
7. **Enum Removals / Renumbering (`GRPC_ENUM_VALUE_REMOVED`, `GRPC_ENUM_NUMBER_CHANGED`)**.
8. **Integer widening (`GRPC_FIELD_INTEGER_WIDENED`)**. A new server can send an `int64` value of `2147483648` that an old `int32` client reads as `-2147483648`. Backward compatibility protects response readers. Forward compatibility protects older servers receiving new requests. Full compatibility checks both directions. Upgrade readers before sending values outside the previous range.

### Safe Protobuf Evolutions

- Adding new fields with unused wire tag numbers (`GRPC_FIELD_ADDED`)
- Widening a request-only `int32` to `int64` or `uint32` to `uint64` in backward mode
- Adding new RPC methods (`GRPC_METHOD_ADDED`), messages (`GRPC_MESSAGE_ADDED`), or enum values (`GRPC_ENUM_VALUE_ADDED`)

## 4. Check & Publish in CI

```bash
# Dry-run against live gRPC consumers
tessera check \
  --server http://localhost:9440 \
  --service orders-api \
  --interface orders-grpc \
  --spec proto/orders/v1/orders.proto \
  --format markdown

# Publish (auto-publishes compatible changes or opens a ChangeSet)
tessera publish \
  --server http://localhost:9440 \
  --service orders-api \
  --interface orders-grpc \
  --spec proto/orders/v1/orders.proto \
  --ref "PR#510"
```

## 5. OTLP Correlation for gRPC Services

When your gRPC servers and clients use OpenTelemetry interceptors (`otelgrpc`), spans automatically carry `rpc.service` and `rpc.method`. Tessera correlates them into `orders.v1.OrderService/GetOrder` edges with live call counts and p50/p95/p99 latency — no extra annotations needed.
