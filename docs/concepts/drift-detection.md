# Drift & Shadow API Detection

Published contracts represent what teams *think* their services expose. OpenTelemetry traces represent what is *actually happening* in production.

Tessera's `DriftAnalyzer` (`GET /api/v1/topology/drift`) continuously reconciles those two worlds across every service (or a single `?service_id=<name-or-id>`) and classifies every discrepancy into five actionable finding kinds.

## Finding Types

| Kind | Severity | What It Means | Recommended Action |
|---|---|---|---|
| `shadow_operation` | `warning` | Live OTLP `SERVER` spans hit an operation not declared in any active contract for that service. | Add the endpoint to the OpenAPI/proto/GraphQL spec and publish, or investigate an undocumented/unintended route. |
| `zombie_operation` | `info` | A contracted operation has **zero observed traffic** for longer than `TESSERA_ZOMBIE_DAYS` (default `30` days) on an instrumented service. | Candidate for safe deprecation and deletion — shrinks your maintenance surface with zero blast radius! |
| `undeclared_consumer` | `warning` | A downstream service is actively calling a producer in live OTLP traffic, but no `declared` dependency exists. | Review and promote with one click (`POST /api/v1/discover/promote-edge`) so future breaking changes coordinate with this consumer. |
| `stale_dependency` | `info` | A `declared` dependency exists between two services, but OTLP shows zero observed calls. | Verify if the consumer already migrated off the producer and clean up the stale dependency. |
| `slo_breach` | `breaking` | Live observed `latency_p99_ms` exceeds contracted `guarantees.latency_p99_ms`, or observed error rate exceeds `guarantees.max_error_rate_pct`. | Page/alert the owning team — runtime behavior violates the service's published SLO contract. |

!!! tip "Smart Noise Prevention"
    Tessera only emits `zombie_operation` findings for services that are actively emitting OTLP telemetry (`observed_operations > 0`), and only emits `shadow_operation` findings for services with at least one published contract — so uninstrumented or newly discovered services never drown you in false alerts.

## Example Drift Report

```bash
curl -s http://localhost:9440/api/v1/topology/drift | jq
```

```json
{
  "generated_at": "2026-12-13T15:00:00Z",
  "counts": {
    "shadow_operation": 1,
    "zombie_operation": 1,
    "undeclared_consumer": 1,
    "slo_breach": 1
  },
  "findings": [
    {
      "kind": "shadow_operation",
      "severity": "warning",
      "service_id": "svc-orders",
      "service_name": "orders-api",
      "operation_key": "POST /orders/internal-reconcile",
      "observed_calls": 412,
      "observed_p99_ms": 38.4,
      "message": "Shadow endpoint \"POST /orders/internal-reconcile\" on orders-api received 412 call(s) but is not in any published contract"
    },
    {
      "kind": "zombie_operation",
      "severity": "info",
      "service_id": "svc-orders",
      "service_name": "orders-api",
      "operation_key": "GET /orders/legacy-export",
      "message": "Zombie operation \"GET /orders/legacy-export\" on orders-api has zero observed traffic in the last 30 days (candidate for safe removal)"
    },
    {
      "kind": "undeclared_consumer",
      "severity": "warning",
      "service_id": "svc-orders",
      "service_name": "orders-api",
      "consumer_service_id": "svc-fulfillment",
      "consumer_name": "fulfillment-worker",
      "observed_calls": 1890,
      "message": "Undeclared consumer \"fulfillment-worker\" called \"orders-api\" 1890 time(s) in live traffic"
    },
    {
      "kind": "slo_breach",
      "severity": "breaking",
      "service_id": "svc-orders",
      "service_name": "orders-api",
      "operation_key": "POST /orders",
      "observed_calls": 9420,
      "observed_p99_ms": 184.5,
      "expected_p99_ms": 120,
      "message": "SLO breach on orders-api (POST /orders): observed p99 184.5ms exceeds contracted 120.0ms"
    }
  ]
}
```

## Promoting Observed Edges to Declared

Turn an `undeclared_consumer` into a first-class declared dependency (so `tessera check` and ChangeSets always include it, even during quiet traffic periods):

```bash
curl -s -X POST http://localhost:9440/api/v1/discover/promote-edge \
  -H "Content-Type: application/json" \
  -d '{
    "consumer_service_id": "fulfillment-worker",
    "producer_service_id": "orders-api",
    "operation_key": "GET /orders/{id}"
  }' | jq
```

You can also query drift directly from AI coding agents via the `tessera_drift_report` MCP tool.
