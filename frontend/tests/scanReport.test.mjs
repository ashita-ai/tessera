import assert from "node:assert/strict";
import test from "node:test";
import {
  checkCounts, contractLocation, filterScanReport, findingLabel, formatCheck, hasScanResults, initialSection, scanReport,
  scanSummary, skippedContracts, skipsPublication, snapshotChanged, snapshotComparison, snapshotGaps,
} from "../src/lib/scanReport.ts";

test("an empty catalog only explains skipped publications for the selected service", () => {
  const problem = { service_name: "catalog", code: "INVALID_OPENAPI", spec_path: "api.yaml" };
  const report = { implementation_findings: [
    problem, { ...problem, service_name: "catalog-admin" }, { ...problem, code: "UNDOCUMENTED_ROUTE" },
  ] };
  assert.deepEqual(skippedContracts(report, "catalog"), [problem]);
  assert.deepEqual(skippedContracts({}, "catalog"), []);
});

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

test("snapshot comparisons count shared keys without treating omissions as zero", () => {
  const changed = { missing_operations: ["GET /items"] };
  assert.equal(snapshotComparison(changed), "");
  assert.equal(snapshotComparison({ ...changed, matched_operations: 0 }), "0 shared operation keys");
  assert.equal(snapshotComparison({ matched_operations: 0 }), "0 shared operation keys");
  assert.equal(snapshotComparison({ ...changed, matched_operations: 1 }), "1 shared operation key");
  assert.equal(snapshotComparison({ matched_operations: 25 }), "25 shared operation keys · Operation lists match.");
  assert.equal(snapshotComparison({}), "Operation lists match.");
});

test("bundled specs stay separate from call sites even when the same pair has both", () => {
  const pair = { consumer: "tool", producer: "inventory" };
  const copy = { ...pair, source: "code:client-snapshot", evidence: "client/copy.yaml → provider/api.yaml", operation_key: "*" };
  const source = { ...pair, source: "code:http", evidence: "client/read.ts:20", operation_key: "GET /items" };
  const report = scanReport({ dependencies: [copy, source] });
  assert.deepEqual(report.links, [copy]);
  assert.deepEqual(report.callers, [source]);
  assert.deepEqual(filterScanReport(report, "copy.yaml").callers, []);
  assert.deepEqual(filterScanReport(report, "read.ts:20").links, []);
  assert.equal(scanReport({ dependencies: [{ ...copy, operation_key: "GET /items" }] }).callers.length, 0);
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

test("prioritizes actionable findings across services and retains every advisory in scanner order", () => {
  const advisory = Array.from({ length: 1300 }, (_, i) => ({
    code: "UNDOCUMENTED_ROUTE", service_name: "first", operation: "GET /route/" + i, spec_path: "first/api.yaml",
  }));
  const checks = [
    ...advisory,
    { code: "RESPONSE_ENVELOPE_MISMATCH", service_name: "last" },
    { code: "CALLED_ROUTE_UNDOCUMENTED", service_name: "last" },
    { code: "INVALID_PROTOBUF", spec_path: "service.proto" },
    { code: "INVALID_OPENAPI", spec_path: "last/api.yaml", service_name: "last" },
    { code: "ANOTHER_CHECK", service_name: "last" },
  ];
  const report = scanReport({ implementation_findings: checks });
  assert.deepEqual([...checkCounts(report.checks)], [
    ["INVALID_OPENAPI", 1], ["INVALID_PROTOBUF", 1], ["CALLED_ROUTE_UNDOCUMENTED", 1],
    ["RESPONSE_ENVELOPE_MISMATCH", 1], ["UNDOCUMENTED_ROUTE", 1300], ["ANOTHER_CHECK", 1],
  ]);
  assert.deepEqual(report.checks.slice(4, -1), advisory);
  assert.equal(checks[0], advisory[0]);
  assert.equal(filterScanReport(report, "  "), report);
  assert.equal(filterScanReport(report, "protobuf import").checks[0].spec_path, "service.proto");
  assert.equal(filterScanReport(report, "FIRST/api.yaml").checks.length, 1300);
  assert.equal(filterScanReport(report, "/route/1299").checks.length, 1);
  assert.equal(skipsPublication(report.checks[1]), false);
});

test("findings expose only matching HTTP caller source from the same producer, method and path", () => {
  const call = { consumer: "client", producer: "orders", operation_key: "GET /items/{itemId}", source: "code:http", evidence: "client/use.ts:9" };
  const finding = {
    code: "CALLED_ROUTE_UNDOCUMENTED", service_name: "orders", operation: "GET /items/{sku}",
    location: "provider/router.ts:31", spec_path: "api/orders.yaml", message: "Missing from the contract.",
  };
  const report = scanReport({
    implementation_findings: [finding, { ...finding, code: "UNDOCUMENTED_ROUTE" }],
    dependencies: [
      call,
      { ...call, operation_key: "POST /items/{itemId}", evidence: "wrong-method" },
      { ...call, operation_key: "GET /items/new", evidence: "wrong-path" },
      { ...call, producer: "stock", evidence: "wrong-producer" },
      { ...call, source: "manifest", evidence: "wrong-kind" },
      { ...call, operation_key: "*", evidence: "wrong-scope" },
      { ...call, evidence: "" },
    ],
  });
  assert.deepEqual(report.checks[0].callers, [call]);
  assert.equal(report.checks[1].callers, undefined);
  assert.equal(finding.callers, undefined);
  const matched = filterScanReport(report, " CLIENT/USE.ts:9 ");
  assert.equal(matched.checks.length, 1);
  assert.equal(matched.callers.length, 1);
  assert.equal(filterScanReport(report, "wrong").checks.length, 0);
  const text = formatCheck(matched.checks[0]);
  for (const term of ["orders", finding.operation, finding.location, finding.spec_path, finding.message, call.evidence, "Verify the caller"]) {
    assert.ok(text.includes(term), text);
  }
  assert.doesNotMatch(text, /wrong|undefined/);
});

test("summaries count distinct invalid files and affected services and retain exact parser locations", () => {
  const invalid = { code: "INVALID_OPENAPI", service_name: "orders", spec_path: "api.yaml", message: 'line 51: mapping key "get" already defined at line 42' };
  const other = { ...invalid, service_name: "app", spec_path: "copy/api.yaml" };
  const report = scanReport({ implementation_findings: [
    invalid, other, { ...other, service_name: "billing" },
    { code: "UNDOCUMENTED_ROUTE", spec_path: "api.yaml", location: "app.ts:40" },
  ] });
  const summary = scanSummary(report);
  assert.deepEqual([...summary.invalidPaths], ["api.yaml", "copy/api.yaml"]);
  assert.deepEqual([...summary.affected], ["orders", "app", "billing"]);
  assert.deepEqual([...summary.byPath], [["api.yaml", 2], ["copy/api.yaml", 2]]);
  assert.equal(contractLocation(invalid), "api.yaml:51");
  assert.ok(formatCheck(invalid).includes("api.yaml:51"));
  assert.match(formatCheck(invalid), /single definition/);
  assert.equal(filterScanReport(report, "copy/api.yaml:51").checks.length, 2);
  assert.equal(contractLocation({ ...invalid, message: "error at line 5" }), "api.yaml");
  assert.equal(contractLocation({ ...invalid, code: "ANOTHER_CHECK" }), "api.yaml");
});

test("used client gaps outrank optional differences, with blocked contracts still first", () => {
  const stale = { consumer: "worker", producer: "orders", missing_operations: ["GET /health"] };
  const used = { consumer: "app", producer: "orders", used_missing_operations: ["GET /mine"] };
  const copies = [stale, used];
  const report = scanReport({ client_snapshots: copies });
  assert.deepEqual(report.snapshots, [used, stale]);
  assert.equal(copies[0], stale);
  assert.equal(scanSummary(report).usedGaps, 1);
  assert.equal(scanSummary(report).changedSnapshots, 2);
  assert.deepEqual(filterScanReport(report, "GET /MINE").snapshots, [used]);
  const called = { code: "CALLED_ROUTE_UNDOCUMENTED" };
  assert.equal(initialSection({ ...report, checks: [called] }), "snapshots");
  assert.equal(initialSection({ ...report, snapshots: [stale], checks: [called] }), "checks");
  assert.equal(initialSection({ ...report, checks: [{ code: "INVALID_OPENAPI" }] }), "checks");
});
