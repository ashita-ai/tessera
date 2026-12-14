import assert from "node:assert/strict";
import test from "node:test";
import { api, ApiError } from "../src/lib/api.ts";
import { filterReviewFiles, filterReviewRoutes, reviewBase, reviewChanges, reviewSummary, routeResult } from "../src/lib/exploreReview.ts";

const empty = { base: "HEAD", base_commit: "abc", files: [], invalid_count: 0, breaking_count: 0 };
const invalid = { path: "billing.proto", error: "unknown type Money" };
const warning = { path: "events.yaml", diff: { protocol: "openapi", warning_count: 2 } };
const info = { path: "stock.graphql", diff: { protocol: "graphql" } };
const breaking = {
  path: "orders.json",
  diff: { protocol: "openapi", breaking_count: 3, is_breaking: true },
  callers: [
    { consumer: "app", producer: "orders", operation_key: "GET /orders" },
    { consumer: "web", producer: "orders", operation_key: "GET /orders/{id}", evidence: "web/list.ts:23" },
  ],
};
const mixed = { ...empty, files: [info, warning, breaking, invalid], invalid_count: 1, breaking_count: 3 };
const route = {
  service_name: "orders", route: "GET /orders/:id", location: "api/server.go:67",
  operation: "GET /orders/{id}", spec_path: "openapi/orders.yaml", callers: breaking.callers,
};
const undocumented = { service_name: "catalog", route: "GET /books", location: "catalog/routes.go:24" };
const routeScan = { commit: empty.base_commit, summary: "Verify moved handlers.", removed: [route, undocumented] };

test("review requires a repository with an advertised Git base", () => {
  assert.equal(reviewBase({ source: "repository", review_base: "main~1" }), "main~1");
  assert.equal(reviewBase({ source: "repository", review_base: "  " }), undefined);
  assert.equal(reviewBase({ source: "repository" }), undefined);
  assert.equal(reviewBase({ source: "kubernetes", review_base: "HEAD" }), undefined);
  assert.equal(reviewBase({ source: "workspace", inputs: ["api.yaml"], review_base: "HEAD" }), undefined);
});

test("review separates change and file counts and puts invalid and breaking files first", () => {
  const result = reviewSummary(mixed);
  assert.deepEqual(result.rows.map(({ file }) => file), [invalid, breaking, warning, info]);
  assert.deepEqual(mixed.files, [info, warning, breaking, invalid]);
  assert.equal(result.headline, "3 breaking changes · 1 invalid file");
  assert.equal(reviewSummary(empty).headline, "No tracked contract changes");
  assert.equal(reviewSummary({ ...empty, files: [warning] }).headline, "No breaking changes detected");
  assert.equal(reviewSummary({ ...empty, files: [invalid, { path: "missing.yaml" }] }).headline, "2 invalid files");
});

test("caller evidence cannot downgrade a breaking result or leak across base revisions", () => {
  const report = { ...empty, files: [{ ...breaking, callers: [], diff: { is_breaking: true } }] };
  assert.equal(reviewSummary(report).headline, "1 breaking change");
  for (const scan of [{ commit: "abc", error: "index failed" }, { commit: "def" }]) {
    const result = reviewSummary({ ...mixed, caller_scan: scan });
    assert.ok(result.callerError);
    assert.equal(result.breaking, 3);
    assert.equal(filterReviewFiles(result.rows, "web").length, 0);
  }
  assert.equal(reviewSummary({ ...mixed, caller_scan: { commit: "abc" } }).callerError, undefined);
});

test("review search surfaces matching caller locations without hiding other potential callers", () => {
  const { rows } = reviewSummary(mixed);
  assert.equal(filterReviewFiles(rows, "  "), rows);
  for (const term of [" LIST.ts:23 ", "Web", "GET /orders/{id}"]) {
    const matches = filterReviewFiles(rows, term);
    assert.equal(matches.length, 1);
    assert.deepEqual(matches[0].file.callers.map((c) => c.consumer), ["web", "app"]);
  }
  assert.equal(breaking.callers[0].consumer, "app");
  assert.equal(filterReviewFiles(rows, "Money")[0].file, invalid);
  assert.equal(filterReviewFiles(rows, "stock")[0].file, info);
  assert.equal(filterReviewFiles(rows, "OpenAPI").length, 2);
  assert.equal(filterReviewFiles(rows, "missing").length, 0);
});

test("review preserves engine order within severity and keeps migration guidance", () => {
  const changes = [
    { severity: "info" }, { severity: "breaking", suggestion: "Keep currency" },
    { severity: "warning" }, { severity: "breaking", suggestion: "Keep total" },
  ];
  assert.deepEqual(reviewChanges(changes), [changes[1], changes[3], changes[2], changes[0]]);
  assert.equal(changes[0].severity, "info");
});

test("route findings survive a clean contract comparison without changing compatibility verdicts", () => {
  for (const report of [empty, mixed]) {
    const withRoutes = { ...report, route_scan: routeScan };
    assert.deepEqual(reviewSummary(withRoutes), reviewSummary(report));
    assert.deepEqual(routeResult(withRoutes).scan.removed, [route, undocumented]);
  }
  assert.deepEqual(routeResult({ ...empty, route_scan: { ...routeScan, removed: [] } }).scan.removed, []);
});

test("route scans with errors, inconsistent revisions or missing data cannot present partial findings or a clean result", () => {
  for (const scan of [undefined, { ...routeScan, removed: null }, { ...routeScan, commit: "" }, { ...routeScan, commit: "def" },
    { ...routeScan, error: "Failed to read tracked sources." }]) {
    const result = routeResult({ ...mixed, route_scan: scan });
    assert.ok(result.error);
    assert.equal(result.scan, undefined);
    if (scan?.error) assert.equal(result.error, scan.error);
  }
});

test("route search matches handlers, specifications and possible callers from the base", () => {
  const routes = routeScan.removed;
  assert.equal(filterReviewRoutes(routes, "  "), routes);
  for (const term of ["Catalog", "/BOOKS", " routes.go:24 "]) {
    assert.deepEqual(filterReviewRoutes(routes, term), [undocumented]);
  }
  for (const term of ["/orders/:id", "server.go:67", "OpenAPI", "orders.yaml", "web/list.ts:23", "web"]) {
    const matches = filterReviewRoutes(routes, term);
    assert.deepEqual(matches.map((row) => row.route), [route.route]);
  }
  assert.equal(filterReviewRoutes(routes, "{id}")[0].callers[0].consumer, "web");
  assert.equal(route.callers[0].consumer, "app");
  assert.deepEqual(filterReviewRoutes(routes, "missing"), []);
});

test("route search brings matching probe references into view without changing the original report", () => {
  const probes = [
    { kind: "startupProbe", chart: "books", location: "templates/app.yaml:45" },
    { kind: "readinessProbe", namespace: "shop", workload: "Deployment/reader", location: "deploy/api.yaml:32" },
  ];
  const rows = [{ ...route, probes }];
  for (const name of ["readiness", "shop", "reader", "api.yaml:32"]) {
    assert.equal(filterReviewRoutes(rows, name)[0].probes[0], probes[1]);
  }
  assert.equal(filterReviewRoutes(rows, "books")[0].probes[0], probes[0]);
  assert.equal(rows[0].probes[0].kind, "startupProbe");
});

test("local review posts no arguments, treats findings as data and reads a fresh report on request", async (t) => {
  const signal = new AbortController().signal;
  const results = [mixed, empty];
  t.mock.method(globalThis, "fetch", async (url, options) => {
    assert.equal(url, "/api/v1/explore/review");
    assert.equal(options.signal, signal);
    assert.equal(options.method, "POST");
    assert.equal(options.body, undefined);
    assert.equal(options.cache, "no-store");
    return Response.json(results.shift());
  });
  assert.deepEqual(await api.exploreReview(signal), mixed);
  assert.deepEqual(await api.exploreReview(signal), empty);
});

test("local review propagates server errors and cancellation without retrying", async (t) => {
  const controller = new AbortController();
  const fetch = t.mock.method(globalThis, "fetch", async (_url, { signal }) => {
    if (signal.aborted) throw signal.reason;
    return Response.json({ code: "REVIEW_RUNNING", error: "Try again later." }, { status: 409 });
  });
  await assert.rejects(api.exploreReview(controller.signal), (error) =>
    error instanceof ApiError && error.status === 409 && error.code === "REVIEW_RUNNING" && error.message === "Try again later.");
  controller.abort();
  await assert.rejects(api.exploreReview(controller.signal), { name: "AbortError" });
  assert.equal(fetch.mock.callCount(), 2);
});

test("route review posts only the explicit opt-in and forwards request cancellation", async (t) => {
  const controller = new AbortController();
  const requests = [];
  t.mock.method(globalThis, "fetch", async (url, { method, body, signal, cache }) => {
    requests.push(url);
    assert.equal(method, "POST");
    assert.equal(body, undefined);
    assert.equal(cache, "no-store");
    assert.equal(signal, controller.signal);
    if (requests.length === 2) {
      return new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason), { once: true }));
    }
    return Response.json({ ...empty, route_scan: routeScan });
  });
  const signal = controller.signal;
  assert.deepEqual((await api.exploreReview(signal, true)).route_scan, routeScan);
  const pending = api.exploreReview(signal, true);
  controller.abort();
  await assert.rejects(pending, { name: "AbortError" });
  assert.deepEqual(requests, ["/api/v1/explore/review?routes=true", "/api/v1/explore/review?routes=true"]);
});
