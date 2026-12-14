import assert from "node:assert/strict";
import test from "node:test";
import { api } from "../src/lib/api.ts";
import { reviewFilter, reviewsForService } from "../src/lib/reviewSearch.ts";

test("a producer and its impacted consumers can both find the review", () => {
  const review = { service_id: "p", affected_services: [{ service_id: "c" }] };
  const other = { service_id: "other", affected_services: null };
  assert.deepEqual(reviewsForService([review, other], "p"), [review]);
  assert.deepEqual(reviewsForService([review, other], "c"), [review]);
  assert.deepEqual(reviewsForService([review, other], "unrelated"), []);
});

test("links can open pending reviews while unexpected filter values fall back to all", () => {
  assert.equal(reviewFilter("pending"), "pending");
  assert.equal(reviewFilter(null), "all");
  assert.equal(reviewFilter("garbage"), "all");
});

test("server-side review filters preserve literal search and pagination", async (t) => {
  t.mock.method(globalThis, "fetch", async (path) => {
    const url = new URL(path, "https://example.test");
    assert.equal(url.pathname, "/api/v1/changesets");
    assert.deepEqual(Object.fromEntries(url.searchParams), {
      status: "pending", q: "a&b / 99%_id", offset: "100", limit: "101",
    });
    return Response.json({ changesets: [] });
  });
  await api.listChangeSets({ status: "pending", q: "a&b / 99%_id", offset: 100, limit: 101 });
});
