# OpenTelemetry Setup Guide

Tessera v2 embeds native OpenTelemetry trace receivers for both **OTLP/gRPC (`:4317`)** and **OTLP/HTTP (`POST :9440/v1/traces`, protobuf or JSON)**. Pointing your existing OpenTelemetry Collector or service SDKs at Tessera builds your live service topology, per-operation traffic metrics, and drift/SLO reports automatically — with zero manual registration.

## Recommended: Tee Traces from Your OpenTelemetry Collector

If you already run an OpenTelemetry Collector (forwarding to Jaeger, Honeycomb, Datadog, Tempo, Better Stack, etc.), add `otlp/tessera` as a second exporter on your `traces` pipeline:

```yaml
receivers:
  otlp:
    protocols:
      grpc:
        endpoint: 0.0.0.0:4317
      http:
        endpoint: 0.0.0.0:4318

processors:
  batch:
    timeout: 5s

exporters:
  # Your existing APM / tracing backend
  otlp/primary:
    endpoint: your-tracing-backend:4317

  # Tee traces into Tessera v2
  otlp/tessera:
    endpoint: tessera:4317
    tls:
      insecure: true

service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlp/primary, otlp/tessera]
```

Prefer OTLP/HTTP instead of gRPC? Use `otlphttp`:

```yaml
exporters:
  otlphttp/tessera:
    endpoint: http://tessera:9440
```

## Direct SDK Configuration (Without a Collector)

Any standard OpenTelemetry SDK can export directly to Tessera over HTTP or gRPC using standard OTel environment variables:

=== "OTLP/HTTP (`:9440/v1/traces`)"

    ```bash
    export OTEL_SERVICE_NAME="orders-api"
    export OTEL_EXPORTER_OTLP_PROTOCOL="http/protobuf"
    export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT="http://localhost:9440/v1/traces"
    ```

=== "OTLP/gRPC (`:4317`)"

    ```bash
    export OTEL_SERVICE_NAME="orders-api"
    export OTEL_EXPORTER_OTLP_PROTOCOL="grpc"
    export OTEL_EXPORTER_OTLP_ENDPOINT="http://localhost:4317"
    ```

## How Tessera Correlates Spans

Use a shared collector or send both sides of a call to the same Tessera process. OTLP/HTTP accepts gzip, JSON and binary Protobuf. The maximum batch size is 16 MiB both on the wire and after decompression. For JSON, send a 32-digit hexadecimal trace ID and 16-digit hexadecimal span IDs. The JSON endpoint returns ingestion counts. A successful binary Protobuf export has an empty Protobuf response.

When services export separately, Tessera pairs a server span with its client parent by trace ID and parent span ID. Either can arrive first. Up to 8,192 unmatched records can wait for two minutes in memory. The receiver records an explicit peer immediately if the client arrives first, so a later server span contributes operation metrics without counting that network call twice. Restarting Tessera clears unmatched records. Previously persisted dependencies remain available.


Tessera extracts topology and latency metrics using standard OpenTelemetry semantic conventions:

1. **Service Identity**: Resource attribute `service.name` maps to `Service.otel_service_name`. Unknown services are auto-created under `Unassigned (Discovered)` and tagged `auto-discovered`.
2. **Operation Key Extraction**:
   - **gRPC**: `rpc.service` + `rpc.method` &rarr; `orders.v1.OrderService/GetOrder`
   - **GraphQL**: `graphql.operation.type` + `graphql.operation.name` &rarr; `Query.order`
   - **HTTP / OpenAPI**: `http.request.method` (or legacy `http.method`) + `http.route` (falling back to `url.path` / `http.target`, stripping query strings) &rarr; `GET /orders/{id}`
3. **Edge Correlation**:
   - **Primary**: Matches `SERVER` spans to their parent `CLIENT` span via `parent_span_id` across services (`parent.service.name -> server.service.name`).
   - **Fallback**: For uncorrelated `CLIENT` spans (e.g., when calling an uninstrumented downstream), reads `peer.service`, `net.peer.name`, or `server.address`.
4. **Error & Latency Aggregation**: Marks errors from `STATUS_CODE_ERROR` or HTTP status `>= 500`, and computes `p50`, `p95`, and `p99` latency buckets in milliseconds.

!!! tip "Send the route template in `http.route`"
    Use router instrumentation such as `otelhttp` or `otelgin` to send `/orders/{id}`. An exact match takes precedence. For a concrete path, Tessera prefers the template with the most literal segments.

    If two active interfaces expose `GET /orders/{id}` and `GET /orders/{orderId}`, a call to `GET /orders/42` could use either. Tessera groups the call under `GET /orders/{}`. A breaking change to either route checks this caller. A change to both counts the call once. Choose the intended interface and operation when declaring the dependency. Tessera cannot recover ambiguity from older calls already stored under a specific template.

## Testing Trace Ingestion with `curl`

Send a valid OTLP/HTTP JSON trace batch directly to `POST /v1/traces`:

```bash
curl -s -X POST http://localhost:9440/v1/traces \
  -H "Content-Type: application/json" \
  -d '{
    "resourceSpans": [
      {
        "resource": {
          "attributes": [{"key": "service.name", "value": {"stringValue": "checkout-svc"}}]
        },
        "scopeSpans": [{
          "spans": [{
            "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
            "spanId": "00f067aa0ba902b7",
            "name": "GET /orders/{id}",
            "kind": 3,
            "startTimeUnixNano": "1734100000000000000",
            "endTimeUnixNano": "1734100000045000000",
            "attributes": [
              {"key": "http.request.method", "value": {"stringValue": "GET"}},
              {"key": "http.route", "value": {"stringValue": "/orders/{id}"}}
            ]
          }]
        }]
      },
      {
        "resource": {
          "attributes": [{"key": "service.name", "value": {"stringValue": "orders-api"}}]
        },
        "scopeSpans": [{
          "spans": [{
            "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
            "spanId": "b7ad6b7169203331",
            "parentSpanId": "00f067aa0ba902b7",
            "name": "GET /orders/{id}",
            "kind": 2,
            "startTimeUnixNano": "1734100000002000000",
            "endTimeUnixNano": "1734100000042000000",
            "attributes": [
              {"key": "http.request.method", "value": {"stringValue": "GET"}},
              {"key": "http.route", "value": {"stringValue": "/orders/{id}"}},
              {"key": "http.response.status_code", "value": {"intValue": "200"}}
            ]
          }]
        }]
      }
    ]
  }' | jq
```

Response:

```json
{
  "spans_processed": 2,
  "services_discovered": 0,
  "edges_recorded": 1,
  "operations_recorded": 1
}
```

Or use the convenience simulator endpoint during onboarding:

```bash
curl -s -X POST http://localhost:9440/api/v1/discover/simulate-trace \
  -H "Content-Type: application/json" \
  -d '{
    "consumer": "checkout-svc",
    "producer": "orders-api",
    "operation": "GET /orders/{id}",
    "calls": 10,
    "latency_ms": 38.0
  }' | jq
```
