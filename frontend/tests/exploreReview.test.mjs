import assert from "node:assert/strict";
import test from "node:test";
import { api, ApiError } from "../src/lib/api.ts";
import {
  filesWithBreakingRule, filterReviewChanges, filterReviewFiles, filterReviewRoutes, filterWireGroups, filterWireIssues, reviewBase, projectRoots, relatedProjects, mappedCall,
  reviewChanges, reviewMatchesSession, reviewSubtitle, reviewSummary, routeAdvisory, routeResult, wireGuidance,
} from "../src/lib/exploreReview.ts";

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
const field = {
  package: "orders", type: "Order", field: "Price", previous_location: "model.go:10",
  location: "types.go:20", before_shape: "number", after_shape: "string",
};
const rename = {
  kind: "renamed", before: "item_id", after: "sku", candidate: true,
  changes: ["sender", "reader"].map((pkg) => ({
    package: pkg, type: "Item", field: "ID", previous_location: pkg + ".go:4", location: pkg + ".go:8",
  })),
};
const wireScan = {
  packages: 3, issues: [], groups: [rename, { kind: "shape_changed", before: "price", changes: [field] }],
};

test("review requires a repository with an advertised Git base", () => {
  assert.equal(reviewBase({ source: "repository", review_base: "main~1" }), "main~1");
  assert.equal(reviewBase({ source: "repository", review_base: "  " }), undefined);
  assert.equal(reviewBase({ source: "repository" }), undefined);
  assert.equal(reviewBase({ source: "kubernetes", review_base: "HEAD" }), undefined);
  assert.equal(reviewBase({ source: "workspace", inputs: ["api.yaml"], review_base: "HEAD" }), undefined);
});

test("pinned reviews identify both revisions and reject a switched session", () => {
  const base = "b".repeat(40);
  const head = "a".repeat(40);
  const pinned = { ...empty, base, base_commit: base, head_commit: head };
  assert.equal(reviewSubtitle("shop", base, head), "shop · Pinned commits · Base bbbbbbbbbbbb → Head aaaaaaaaaaaa");
  assert.match(reviewSubtitle("shop", "main"), /Working tree vs main.*Stage new files/);
  assert.equal(reviewMatchesSession(pinned, base, head), true);
  assert.equal(reviewMatchesSession(pinned, base, head.slice(0, 12)), false);
  assert.equal(reviewMatchesSession(pinned, head, head), false);
  assert.equal(reviewMatchesSession(pinned, base), false);
  assert.equal(reviewMatchesSession({ ...pinned, head_commit: undefined }, base, head), false);
  assert.equal(reviewMatchesSession(empty, "HEAD"), true);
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

test("Go JSON field risks lead an otherwise clean review and stay independent of contracts and routes", () => {
  for (const files of [[], [warning]]) {
    const report = { ...empty, files, wire_scan: wireScan, route_scan: routeScan };
    const summary = reviewSummary(report);
    assert.equal(summary.headline, "Advisory · 3 Go JSON fields to review");
    assert.equal(summary.wire.fields, 3);
    assert.equal(summary.wire.incomplete, false);
    assert.equal(summary.breaking, 0);
    assert.equal(summary.invalid, 0);
    assert.deepEqual(routeResult(report).scan, routeScan);
  }
  const result = reviewSummary({ ...mixed, wire_scan: wireScan });
  assert.equal(result.headline, reviewSummary(mixed).headline);
  assert.equal(result.wire.advisory, "Advisory · 3 Go JSON fields to review");
  assert.equal(reviewSummary(empty).wire, undefined);
});

test("partial Go reviews explain missing coverage without suppressing the available evidence", () => {
  const issue = { location: "legacy/order.go:4", message: "Skipped Order due to custom marshaling." };
  const clean = { ...wireScan, groups: [] };
  assert.equal(reviewSummary({ ...empty, wire_scan: clean }).wire.advisory, undefined);
  for (const details of [{ error: "Missing Git objects." }, { issues: [issue] }]) {
    const missed = reviewSummary({ ...empty, wire_scan: { ...clean, ...details } });
    assert.equal(missed.headline, "Go JSON check incomplete");
    assert.equal(missed.wire.incomplete, true);
    const partial = reviewSummary({ ...empty, wire_scan: { ...wireScan, ...details } });
    assert.equal(partial.wire.incomplete, true);
    assert.deepEqual(partial.wire.scan.groups, wireScan.groups);
  }
  const issues = [issue, { location: "cart.go:9", message: "Cannot parse." }];
  assert.equal(filterWireIssues(issues, " "), issues);
  assert.deepEqual(filterWireIssues(issues, "order.go:4"), [issue]);
  assert.deepEqual(filterWireIssues(issues, " CUSTOM "), [issue]);
});

test("Go JSON gaps can be found by custom method and either revision", () => {
  const issue = { location: "item.go:12", message: "Skipped Item", codecs: [
    { method: "UnmarshalJSON", base: "old.go:9", target: "new.go:4", changed: true },
    { method: "MarshalText", ambiguous: true, changed: false },
  ], removed_tags: [{ key: "order_id", symbol: "Item.OrderID", base: "fields.go:8",
    embedded: { embedding: "item.go:14", symbol: "common.Fields.ID", declaration: "common/id.go:9" } }] };
  const issues = [{ location: "other.go:2", message: "Cannot parse" }, issue];
  for (const query of [" UNMARSHALJSON ", "old.go", "new.go:4", "marshaltext", "order_id", "item.orderid", "fields.go:8", "common.fields.id", "item.go:14", "common/id.go:9"]) {
    assert.deepEqual(filterWireIssues(issues, query), [issue]);
  }
  assert.deepEqual(filterWireIssues(issues, "unrelated"), []);
});

test("Go JSON guidance preserves uncertain renames and explains distinct migration risks", () => {
  assert.equal(wireGuidance(rename).label, "Possible rename");
  assert.match(wireGuidance(rename).advice, /Confirm/);
  assert.equal(wireGuidance({ ...rename, candidate: false }).label, "Key renamed");
  assert.match(wireGuidance({ kind: "removed" }).advice, /optional/);
  assert.match(wireGuidance({ kind: "ignored" }).advice, /skip/);
  const strict = { kind: "strict_addition", before: "", after: "priority", changes: [{ uses: [{ strict_at: "decoder.go:18" }] }] };
  assert.match(wireGuidance(strict).advice, /readers before writers/);
  for (const term of ["strict", "priority", "decoder.go:18"]) {
    assert.equal(filterWireGroups([strict], term)[0].after, "priority");
  }
  assert.match(wireGuidance({ kind: "shape_changed", changes: [{ after_shape: "array[2]" }] }).advice, /silently drops/);
  assert.match(wireGuidance({ kind: "shape_changed" }).advice, /both shapes/);
});

test("Go JSON search keeps server order, field context and deep base references intact", () => {
  const changes = Array.from({ length: 80 }, (_, i) => ({
    ...field, type: "Item" + i, uses: Array.from({ length: 50 }, (_, j) => ({
      kind: i === 79 && j === 49 ? "JSON decode" : "Field access", location: "read" + i + ".go:" + j,
    })),
  }));
  const groups = [rename, { ...wireScan.groups[1], changes }];
  assert.equal(filterWireGroups(groups, "  "), groups);
  for (const term of ["item_id", "SKU", "possible rename", "reader.go:8"]) {
    assert.equal(filterWireGroups(groups, term)[0].before, "item_id");
  }
  for (const term of ["number", "string", "model.go:10", "types.go:20", "shape changed", "price"]) {
    assert.equal(filterWireGroups(groups, term)[0].before, "price");
  }
  assert.equal(filterWireGroups(groups, "orders.Item79.PRICE")[0].changes[0].type, "Item79");
  for (const term of ["read79.go:49", " JSON DECODE "]) {
    const [match] = filterWireGroups(groups, term);
    assert.equal(match.changes.length, 80);
    assert.equal(match.changes[0].uses.length, 50);
    assert.equal(match.changes[0].uses[0].location, "read79.go:49");
    assert.equal(match.changes[1], changes[0]);
  }
  assert.equal(changes[0].type, "Item0");
  assert.equal(changes[79].uses[0].location, "read79.go:0");
  assert.deepEqual(filterWireGroups(groups, "unrelated"), []);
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
  const withGo = { ...mixed, wire_scan: wireScan };
  const results = [withGo, empty];
  t.mock.method(globalThis, "fetch", async (url, options) => {
    assert.equal(url, "/api/v1/explore/review");
    assert.equal(options.signal, signal);
    assert.equal(options.method, "POST");
    assert.equal(options.body, undefined);
    assert.equal(options.headers["X-Tessera-Session"], "current");
    assert.equal(options.cache, "no-store");
    return Response.json(results.shift());
  });
  assert.deepEqual(await api.exploreReview(signal, "current"), withGo);
  assert.deepEqual(await api.exploreReview(signal, "current"), empty);
});

test("local review propagates server errors and cancellation without retrying", async (t) => {
  const controller = new AbortController();
  const fetch = t.mock.method(globalThis, "fetch", async (_url, { signal }) => {
    if (signal.aborted) throw signal.reason;
    return Response.json({ code: "REVIEW_RUNNING", error: "Try again later." }, { status: 409 });
  });
  await assert.rejects(api.exploreReview(controller.signal, "current"), (error) =>
    error instanceof ApiError && error.status === 409 && error.code === "REVIEW_RUNNING" && error.message === "Try again later.");
  controller.abort();
  await assert.rejects(api.exploreReview(controller.signal, "current"), { name: "AbortError" });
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
  assert.deepEqual((await api.exploreReview(signal, "current", true)).route_scan, routeScan);
  const pending = api.exploreReview(signal, "current", true);
  controller.abort();
  await assert.rejects(pending, { name: "AbortError" });
  assert.deepEqual(requests, ["/api/v1/explore/review?routes=true", "/api/v1/explore/review?routes=true"]);
});

test("base references link to unambiguous code roots on the map", () => {
  const nodes = ["backend", "nested", "duplicate", "duplicate"].map((name, id) => ({ name, id: String(id) }));
  const roots = projectRoots([
    { name: "backend", root_path: "api" }, { name: "nested", root_path: "api/nested" },
    { name: "unknown", root_path: "api/missing" }, { name: "duplicate", root_path: "api/ambiguous" },
    { name: "backend", root_path: "other" }, { name: "nested", root_path: "other" },
  ].map((entry) => ({ ...entry, source: "code-marker" })), nodes);
  const group = (...paths) => ({ changes: [{ uses: paths.map((location) => ({ location })) }] });
  assert.deepEqual(relatedProjects(group("api/nested/job.go:4", "api/sub/main.go:4", "api/main.go:8"), roots), nodes.slice(0, 2));
  assert.deepEqual(relatedProjects(group("api/nested/job.go:4"), roots), [nodes[1]]);
  assert.deepEqual(relatedProjects(group("api/missing/go.go:1", "api/ambiguous/file.go:4", "other/ambiguous.go:6", "api2/file.go:10"), roots), []);
});

test("base decoder links need an exact static match in the visible map", () => {
  const call = { role: "response", operation: "GET /jobs", consumer: "reader", producer: "jobs", call: "reader.go:18", decode: "reader.go:35" };
  const edge = { consumer_id: "reader id", consumer_name: "reader", producer_name: "jobs", operations: [{ source: "static", operation_key: call.operation }] };
  assert.equal(mappedCall(call, { edges: [edge] }), "/services/reader%20id?tab=dependencies&operation=GET%20%2Fjobs");
  for (const graph of [undefined, { edges: [] }, { edges: [edge, edge] }, { edges: [{ ...edge, producer_name: "tasks" }] },
    { edges: [{ ...edge, operations: [{ source: "traffic", operation_key: call.operation }] }] }]) {
    assert.equal(mappedCall(call, graph), undefined);
  }
  const changes = [{ package: "api", type: "Result", field: "Values", calls: [{ ...call, operation: "GET /other" }, call] }];
  assert.equal(filterWireGroups([{ kind: "removed", before: "items", changes }], "/jobs")[0].changes[0].calls[0], call);
});

test("freeze verifies the pin, effective policy and route comparison before offering a CI command", async () => {
  const { freezeMatchesSession, freezeHeading } = await import("../src/lib/exploreReview.ts");
  const base = "a".repeat(40), head = "b".repeat(40);
  const report = {
    ...empty, base_commit: base, head_commit: head,
    route_scan: { ...routeScan, removed: [], commit: base },
    brief: { freeze: true, gate: "pass", status: "no_findings", base_commit: base, head_commit: head, coverage: { route_check: "compared" } },
  };
  assert.ok(freezeMatchesSession(report, base, head));
  assert.match(freezeHeading(report), /passes/);
  assert.equal(freezeMatchesSession(report, base), false);
  assert.equal(freezeMatchesSession(report, head, base), false);
  for (const invalid of [{ freeze: false }, { gate: undefined }, { base_commit: head }, { head_commit: base }, { coverage: { route_check: "failed" } }]) {
    assert.ok(!freezeMatchesSession({ ...report, brief: { ...report.brief, ...invalid } }, base, head));
  }
  const working = { ...report, head_commit: undefined, brief: { ...report.brief, head_commit: undefined } };
  assert.ok(freezeMatchesSession(working, "HEAD", undefined, base));
  assert.ok(!freezeMatchesSession(working, "HEAD", undefined, head));
  assert.ok(!freezeMatchesSession({ ...working, base_commit: "HEAD; unexpected" }, "HEAD"));
  assert.ok(!freezeMatchesSession({ ...report, route_scan: routeScan }, base, head));
  assert.match(freezeHeading({ ...report, brief: { ...report.brief, gate: "fail" } }), /block/);
});

test("search changed test references without attributing new callers", () => {
  const changed = { ...route, test_references: ["tests/retired.test.ts:17"] };
  const rows = [route, changed];
  assert.deepEqual(filterReviewRoutes(rows, "RETIRED.test.ts:17"), [changed]);
  assert.equal(filterReviewRoutes(rows, "retired")[0].callers, route.callers);
  assert.deepEqual(filterReviewRoutes(rows, "not-found.spec.js"), []);
});

test("breaking rule selection and operation search keep full counts and exclude unrelated warnings", () => {
  const change = { severity: "breaking", code: "RESPONSE_TYPE_CHANGED", field_path: "name", operation: "GET /books", affected_operations: ["GET /magazines"] };
  const warning = { ...change, severity: "warning", operation: "GET /authors" };
  const rows = [change, warning].map(c => ({ file: { diff: { changes: [c] } } }));
  const files = filesWithBreakingRule(rows, change.code);
  assert.deepEqual(files, [rows[0]]);
  assert.equal(filesWithBreakingRule(rows, ""), rows);
  assert.deepEqual(filesWithBreakingRule([{ file: { error: "invalid" } }], change.code), []);
  const changes = [change, warning];
  assert.equal(filterReviewChanges(changes, " "), changes);
  for (const query of ["get /books", "BREAKING", "books "]) {
    assert.deepEqual(filterReviewChanges(changes, query), [change]);
  }
  for (const query of ["name", "Response_type", "magazines"]) {
    assert.deepEqual(filterReviewChanges(changes, query), changes);
  }
  assert.deepEqual(filterReviewChanges(changes, "unrelated"), []);
  assert.equal(rows.length, 2);
});

test("a freeze carries the active preview session outside the URL", async (t) => {
  const { signal } = new AbortController();
  t.mock.method(globalThis, "fetch", async (url, options) => {
    assert.equal(url, "/api/v1/explore/review?freeze=true");
    assert.equal(options.method, "POST");
    assert.equal(options.cache, "no-store");
    assert.equal(options.signal, signal);
    assert.equal(options.headers["X-Tessera-Session"], "active");
    return Response.json(empty);
  });
  assert.deepEqual(await api.exploreFreeze(signal, "active"), empty);
});

test("route checks distinguish response keys, missing registrations and coverage gaps", () => {
  const scan = { ...routeScan, removed: [], response_maps: [{ route: route.route, removed: [{ field: "item" }] }] };
  assert.equal(routeAdvisory(routeResult({ ...empty, route_scan: scan }).scan), "Advisory · 1 removed response key");
  assert.equal(routeAdvisory({ ...scan, removed: [route], response_maps: [...scan.response_maps, { unresolved: true }] }),
    "Advisory · 1 possible route removal · 1 removed response key · 1 unresolved response");
  assert.equal(routeAdvisory({ ...routeScan, removed: [] }), undefined);
  assert.ok(routeResult({ ...empty, route_scan: { ...scan, response_maps: {} } }).error);
  assert.equal(routeAdvisory(routeResult({ ...empty, route_scan: { ...scan, commit: "wrong" } }).scan), undefined);
});

test("a review waits for its trace while another session stays independent", async t => {
  const trace = Promise.withResolvers();
  const requests = [];
  t.mock.method(globalThis, "fetch", async (url, { headers }) => {
    requests.push([url, headers["X-Tessera-Session"]]);
    if (url.endsWith("impact")) return trace.promise;
    return Response.json(empty);
  });
  const signal = new AbortController().signal;
  const pending = api.exploreImpact({ file: "client.ts" }, signal, "local");
  const review = api.exploreReview(signal, "local");
  await api.exploreReview(signal, "second");
  assert.deepEqual(requests, [
    ["/api/v1/explore/impact", "local"],
    ["/api/v1/explore/review", "second"],
  ]);
  trace.resolve(Response.json({ code: "IMPACT_UNAVAILABLE" }, { status: 422 }));
  await assert.rejects(pending, error => error.status === 422);
  assert.deepEqual(await review, empty);
  assert.deepEqual(requests.slice(2), [["/api/v1/explore/review", "local"]]);
});

test("cancelling a queued check skips its request and keeps later checks in order", async t => {
  const trace = Promise.withResolvers();
  const requests = [];
  t.mock.method(globalThis, "fetch", async url => {
    requests.push(url);
    return url.endsWith("impact") ? trace.promise : Response.json(empty);
  });
  const signal = new AbortController().signal;
  const pending = api.exploreImpact({ file: "client.ts" }, signal, "local");
  const controller = new AbortController();
  const history = api.exploreHistory(controller.signal, "local");
  const review = api.exploreReview(signal, "local");
  controller.abort();
  assert.deepEqual(requests, ["/api/v1/explore/impact"]);
  trace.resolve(Response.json({}));
  await pending;
  await assert.rejects(history, { name: "AbortError" });
  await review;
  assert.deepEqual(requests, ["/api/v1/explore/impact", "/api/v1/explore/review"]);
});

test("route review separates newly optional keys from removals and rejects missing coordinates", () => {
  const key = { field: "title", location: "main.go:8", target: "types.go:2" };
  const scan = { ...routeScan, removed: [], response_maps: [{ route: route.route, made_optional: [key] }] };
  assert.equal(routeAdvisory(routeResult({ ...empty, route_scan: scan }).scan), "Advisory · 1 newly optional key");
  const both = { ...scan, response_maps: [{ ...scan.response_maps[0], removed: [{ field: "author" }] }] };
  assert.equal(routeAdvisory(both), "Advisory · 1 removed response key · 1 newly optional key");
  for (const made_optional of [{}, [], [null], [{ ...key, target: "" }]]) {
    const bad = { ...scan, response_maps: [{ route: route.route, made_optional }] };
    assert.ok(routeResult({ ...empty, route_scan: bad }).error);
  }
});

test("a client reading an added field gets a rollout advisory with candidate coordinates", () => {
  const key = { field: "name", location: "types.go:2", encode: "main.go:9" };
  const read = { consumer: "web", call: "read.ts:1", key, possible_read: { field: "name", body: "read.ts:2", location: "read.ts:3" } };
  const result = new_reads => routeResult({ ...empty,
    route_scan: { ...routeScan, removed: [], response_maps: [{ route: route.route, new_reads }] } });
  assert.equal(routeAdvisory(result([read]).scan), "Advisory · 1 new client read");
  for (const reads of [{}, [], [null], [{ ...read, call: "" }], [{ ...read, key: null }],
    [{ ...read, possible_read: null }], [{ ...read, key: { ...key, field: "other" } }]]) {
    assert.ok(result(reads).error);
  }
});

test("route move keeps the old path searchable and requires both named handlers", () => {
  const from = { file: "app.go", name: "loadCatalog", start: 4, end: 8 };
  const move = { route: "POST /search", registration: "main.go:42", base_handler: from, target_handler: { ...from, start: 5 } };
  const moved = { ...route, possible_move: move };
  for (const query of [route.route, "search", "app.go", "main.go:42", "loadCatalog"]) {
    assert.deepEqual(filterReviewRoutes([moved], query), [moved]);
  }
  const check = possible_move => routeResult({ ...empty, route_scan: { ...routeScan, removed: [{ ...route, possible_move }] } });
  assert.ok(check(move).scan);
  for (const invalid of [null, {}, { ...move, registration: "" }, { ...move, target_handler: null },
    { ...move, base_handler: { ...from, name: "other" } }]) {
    assert.ok(check(invalid).error);
  }
});

test("response type changes need distinct types and both key locations", () => {
  const key = { field: "price", location: "main.go:4", target: "main.go:9", json_type: "number", target_type: "string" };
  const result = changed_types => routeResult({ ...empty, route_scan: {
    ...routeScan, removed: [], response_maps: [{ route: route.route, changed_types }],
  } });
  assert.equal(routeAdvisory(result([key]).scan), "Advisory · 1 response type change");
  for (const invalid of [{}, [], [null], [{ ...key, target: "" }], [{ ...key, json_type: "string" }], [{ ...key, target_type: {} }]]) {
    assert.ok(result(invalid).error);
  }
});

test("new route rollout checks require both updated source locations", () => {
  const call = { producer: "catalog", consumer: "storefront", operation: "GET /page", call: "client.ts:3", registration: "main.go:6" };
  const result = new_route_calls => routeResult({ ...empty, route_scan: { ...routeScan, removed: [], new_route_calls } });
  assert.equal(routeAdvisory(result([call]).scan), "Advisory · 1 call to a new route");
  for (const invalid of [{}, [null], [{ ...call, registration: "" }], [{ ...call, operation: 42 }]]) {
    assert.ok(result(invalid).error);
  }
});

test("a changed component shared by unchanged documents keeps the comparison incomplete", () => {
  const gaps = [{ path: "common.yaml", referring_contracts: 1, example_reference: "api.yaml:7" }];
  assert.equal(reviewSummary({ ...empty, shared_component_gaps: gaps }).headline, "Shared OpenAPI comparison incomplete");
  assert.match(reviewSummary({ ...mixed, shared_component_gaps: gaps }).headline, /3 breaking changes.*1 invalid file.*incomplete/);
});

test("Go error branch advisories require complete source coordinates and status arguments", () => {
  const after = { error_symbol: "ErrLow", line: 3, status_line: 4, writer: "writeError", status_argument: 409 };
  const change = { service_name: "catalog", route: "POST /orders", file: "main.go", after };
  const result = go_error_branches => routeResult({ ...empty, route_scan: { ...routeScan, removed: [], go_error_branches } });
  assert.equal(routeAdvisory(result([change]).scan), "Advisory · 1 error branch change");
  assert.ok(result([{ ...change, before: { ...after, status_argument: 500 } }]).scan);
  for (const invalid of [{}, [null], [{ ...change, before: after }], [{ ...change, after: undefined }],
    [{ ...change, after: { ...after, status_argument: 200 } }], [{ ...change, after: { ...after, line: 5 } }]]) {
    assert.ok(result(invalid).error);
  }
});
