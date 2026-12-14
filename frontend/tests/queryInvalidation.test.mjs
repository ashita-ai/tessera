import assert from "node:assert/strict";
import test from "node:test";
import { MutationObserver, onlineManager, QueryClient, QueryObserver } from "@tanstack/react-query";
import { api } from "../src/lib/api.ts";
import { createWorkspaceClient, invalidateContracts, invalidateDependencies, refreshOnReturn, refreshView } from "../src/lib/queryInvalidation.ts";

function offlineWorkspace(t) {
  const client = createWorkspaceClient();
  const online = onlineManager.isOnline();
  client.mount();
  onlineManager.setOnline(false);
  t.after(() => {
    client.unmount();
    client.clear();
    onlineManager.setOnline(online);
  });
  return client;
}

test("review writes fail once when disconnected and cannot replay on reconnect", async (t) => {
  const client = offlineWorkspace(t);
  const paths = [];
  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(init.method, "POST");
    paths.push(url);
    throw new TypeError("offline");
  });
  const actions = {
    "force-publish": () => api.forcePublishChangeSet("review", { reason: "verified migration" }),
    withdraw: () => api.withdrawChangeSet("review"),
    refresh: () => api.refreshChangeSet("review"),
    "rebase/preview": () => api.previewRebase("review", {}),
    rebase: () => api.rebaseChangeSet("review", { choices: {}, rebase_token: "test" }),
    acknowledge: () => api.acknowledgeChangeSet("review", {
      consumer_service_id: "shop", response: "approved", expected_acknowledgment_id: "none",
    }),
  };
  const expected = Object.keys(actions).map((action) => "/api/v1/changesets/review/" + action);
  const requests = Object.values(actions).map((mutationFn) =>
    assert.rejects(new MutationObserver(client, { mutationFn }).mutate(), /offline/));
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(paths, expected);
  assert.equal(client.isMutating(), 0);
  onlineManager.setOnline(true);
  await Promise.all(requests);
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(paths, expected);
});

test("a reachable local review updates immediately even while the browser reports offline", async (t) => {
  const client = offlineWorkspace(t);
  const key = ["changeset", "local"];
  const review = new QueryObserver(client, {
    queryKey: key, initialData: { status: "pending" },
    queryFn: async () => ({ status: "withdrawn" }),
  });
  t.after(review.subscribe(() => {}));
  const withdraw = new MutationObserver(client, {
    mutationFn: async () => true, onSettled: () => invalidateContracts(client),
  });
  const request = withdraw.mutate();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(client.getQueryData(key).status, "withdrawn");
  assert.equal(await request, true);
});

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
