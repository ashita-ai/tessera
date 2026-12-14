import assert from "node:assert/strict";
import test from "node:test";
import { api, ApiError } from "../src/lib/api.ts";

test("promotion preserves the interface and deletion checks the exact version seen by the reviewer", async (t) => {
  const request = {
    consumer_service_id: "shop", producer_service_id: "catalog",
    interface_id: "private", operation_key: "Query.item",
  };
  const saved = { ...request, id: "item", updated_at: "2026-04-05T08:10:42.000000123+02:00" };
  t.mock.method(globalThis, "fetch", async (path, init) => {
    if (init.method === "POST") {
      assert.equal(path, "/api/v1/discover/promote-edge");
      assert.deepEqual(JSON.parse(init.body), request);
      return Response.json(saved);
    }
    assert.equal(init.method, "DELETE");
    const url = new URL(path, "https://example.test");
    assert.equal(url.pathname, "/api/v1/dependencies/item");
    assert.equal(url.searchParams.get("expected_updated_at"), saved.updated_at);
    return Response.json({ code: "DECLARATION_STALE", error: "changed" }, { status: 409 });
  });
  const dep = await api.promoteEdge(request);
  await assert.rejects(api.deleteDependency(dep), (err) => err instanceof ApiError && err.code === "DECLARATION_STALE");
});
