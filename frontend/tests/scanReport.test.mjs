import assert from "node:assert/strict";
import test from "node:test";
import { findingLabel, hasScanResults, initialSection, scanReport, skipsPublication, snapshotChanged, snapshotGaps } from "../src/lib/scanReport.ts";

test("server contracts stay separate from bundled clients, with operation differences searchable", () => {
  const result = {
    specs: [{ service_name: "catalog", rel_path: "server/api.yaml", protocol: "openapi" }],
    client_snapshots: [
      { consumer: "worker", producer: "catalog", rel_path: "worker/copy.yaml" },
      { consumer: "app", producer: "catalog", rel_path: "app/copy.yaml", producer_path: "server/api.yaml",
        missing_operations: ["GET /products"], extra_operations: ["GET /legacy"] },
    ],
  };
  const report = scanReport(result);
  assert.equal(initialSection(report), "snapshots");
  assert.deepEqual(report.contracts, result.specs);
  assert.equal(report.snapshots[0].consumer, "app");
  assert.equal(snapshotChanged(report.snapshots[1]), false);
  assert.equal(scanReport(result, "legacy").snapshots.length, 1);
  assert.equal(scanReport(result, "products").snapshots.length, 1);
  assert.equal(result.client_snapshots[0].consumer, "worker");
});

test("operation evidence, manifest fields and general links remain distinct through search", () => {
  const result = {
    dependencies: [
      { consumer: "ui", producer: "db", operation_key: "*", source: "code:database" },
      { consumer: "ui", producer: "queue", source: "env" },
      { consumer: "ui", producer: "api", source: "tessera.yaml", operation_key: "POST /jobs", used_fields: ["job.id"] },
      ...Array.from({ length: 100 }, (_, i) => ({
        consumer: "ui", producer: "api", source: "code:http", operation_key: "GET /jobs/" + i, evidence: "src/calls.ts:" + i,
      })),
    ],
  };
  const report = scanReport(result);
  assert.equal(initialSection(report), "callers");
  assert.equal(report.callers.length, 101);
  assert.equal(report.links.length, 2);
  assert.equal(scanReport(result, " CALLS.ts:99 ").callers[0].operation_key, "GET /jobs/99");
  assert.equal(scanReport(result, "job.id").callers[0].source, "tessera.yaml");
  assert.equal(scanReport(result, "code:database").links.length, 1);
});

test("invalid specifications take precedence over static advisory findings", () => {
  const result = {
    implementation_findings: [
      { code: "UNDOCUMENTED_ROUTE", location: "routes.go:31" },
      { code: "ROUTE_PREFIX_UNVERIFIED" },
      { code: "RESPONSE_ENVELOPE_MISMATCH", operation: "GET /v1" },
      { code: "INVALID_OPENAPI", spec_path: "broken.yaml" },
    ],
  };
  const report = scanReport(result);
  assert.equal(hasScanResults(result), true);
  assert.equal(initialSection(report), "checks");
  assert.equal(report.checks[0].code, "INVALID_OPENAPI");
  assert.equal(report.checks.filter(skipsPublication).length, 1);
  assert.equal(scanReport(result, "shape mismatch").checks[0].operation, "GET /v1");
  assert.equal(scanReport(result, "routes.go:31").checks.length, 1);
  assert.equal(findingLabel("FUTURE_CODE"), "FUTURE_CODE");
});

test("empty and legacy scan responses tolerate absent arrays and preserve runtime details", () => {
  const empty = { services: null, dependencies: null, specs: [] };
  assert.equal(hasScanResults(empty), false);
  const old = { services: [{ name: "catalog", runtime_needs: { queues: ["notifications"] } }] };
  assert.equal(scanReport(old, "notifications").nodes.length, 1);
});

test("calls missing from a client copy appear first and only once", () => {
  const groups = snapshotGaps({
    used_missing_operations: ["POST /items"],
    missing_operations: ["GET /items", "POST /items"],
    extra_operations: ["PATCH /old"],
  });
  assert.deepEqual(groups.map((group) => group.ops), [["POST /items"], ["GET /items"], ["PATCH /old"]]);
  assert.equal(skipsPublication({ code: "CALLED_ROUTE_UNDOCUMENTED" }), false);
});

test("finds canonical workloads by the Kubernetes Service name", () => {
  const result = { services: [{ name: "stock", service_aliases: ["shop-public"] }] };
  assert.deepEqual(scanReport(result, "shop-public").nodes.map(node => node.name), ["stock"]);
});

test("source route matches are searchable separately from findings and traffic", () => {
  const route = {
    service_name: "inventory",
    operation: "GET /items/{sku}",
    route: "GET /v2/items/{id}",
    location: "src/store.py:72",
    spec_path: "api/catalog.yaml",
  };
  const result = { route_matches: [route] };
  assert.equal(hasScanResults(result), true);
  for (const term of ["INVENTORY", "{sku}", "/v2/items", "store.py:72", "catalog.yaml"]) {
    const report = scanReport(result, term);
    assert.equal(initialSection(report), "routes");
    assert.deepEqual(report.routes, [route]);
    assert.equal(report.checks.length + report.callers.length, 0);
  }
  assert.equal(scanReport(result, "missing").routes.length, 0);
});
