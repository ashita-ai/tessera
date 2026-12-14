import assert from "node:assert/strict";
import test from "node:test";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { invalidateContracts, invalidateDependencies, refreshOnReturn, refreshView } from "../src/lib/queryInvalidation.ts";

test("dependency changes invalidate both service views and stale approval data", async () => {
  const client = new QueryClient();
  const related = [["service", "caller"], ["service", "producer"], ["changeset", "pending"], ["drift"], ["blast-radius", "producer"]];
  const unrelated = [["contracts", "iface"], ["changesets", "pending"], ["teams"]];
  for (const key of [...related, ...unrelated]) client.setQueryData(key, {});
  await invalidateDependencies(client);
  for (const key of related) assert.equal(client.getQueryState(key).isInvalidated, true);
  for (const key of unrelated) assert.equal(client.getQueryState(key).isInvalidated, false);
  await invalidateContracts(client);
  assert.equal(client.getQueryState(["contracts", "iface"]).isInvalidated, true);
  assert.equal(client.getQueryState(["changesets", "pending"]).isInvalidated, true);
  assert.equal(client.getQueryState(["teams"]).isInvalidated, false);
  client.clear();
});

test("a resolution seen by polling updates pending badges and previews without refetching itself", async () => {
  const client = new QueryClient();
  const related = [["changesets", "participant", "caller"], ["changesets", "pending"], ["changeset", "other"], ["stats"], ["topology"]];
  const current = ["changeset", "this-review"];
  for (const key of [...related, current]) client.setQueryData(key, {});
  await invalidateContracts(client, "this-review");
  for (const key of related) assert.equal(client.getQueryState(key).isInvalidated, true);
  assert.equal(client.getQueryState(current).isInvalidated, false);
  client.clear();
});

test("foreground checks respect drafts, stale time and loaded pages; explicit refresh targets active views", async (t) => {
  let editing = true;
  globalThis.document = { querySelector: (selector) => selector === '[aria-modal="true"]' && editing };
  t.after(() => { delete globalThis.document; });
  const client = new QueryClient({ defaultOptions: { queries: {
    refetchOnWindowFocus: refreshOnReturn, refetchOnMount: false, staleTime: 20_000,
  } } });
  t.after(() => client.clear());
  const requests = [];
  for (const [view, data, updatedAt] of [
    ["topology", {}, 1],
    ["changesets", { pages: [{}] }, 1],
    ["audit", { pages: [{}, {}] }, 1],
    ["stats", {}, Date.now()],
    ["inactive", {}, 1],
  ]) {
    const observer = new QueryObserver(client, {
      queryKey: [view], initialData: data, initialDataUpdatedAt: updatedAt,
      queryFn: () => { requests.push(view); return data; },
    });
    if (view !== "inactive") t.after(observer.subscribe(() => {}));
  }
  client.getQueryCache().onFocus();
  assert.deepEqual(requests, []);
  editing = false;
  client.getQueryCache().onFocus();
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(requests.sort(), ["changesets", "topology"]);
  requests.length = 0;
  client.getQueryCache().onFocus();
  assert.deepEqual(requests, []);
  await refreshView(client);
  assert.deepEqual(requests.sort(), ["audit", "changesets", "stats", "topology"]);
});
