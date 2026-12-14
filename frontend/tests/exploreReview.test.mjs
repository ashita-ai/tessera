import assert from "node:assert/strict";
import test from "node:test";
import { api, ApiError } from "../src/lib/api.ts";
import { filterReviewFiles, reviewBase, reviewChanges, reviewSummary } from "../src/lib/exploreReview.ts";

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

test("review requires a repository with an advertised Git base", () => {
  assert.equal(reviewBase({ source: "repository", review_base: "main~1" }), "main~1");
  assert.equal(reviewBase({ source: "repository", review_base: "  " }), undefined);
  assert.equal(reviewBase({ source: "repository" }), undefined);
  assert.equal(reviewBase({ source: "kubernetes", review_base: "HEAD" }), undefined);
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
