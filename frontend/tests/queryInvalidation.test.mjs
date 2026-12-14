import assert from "node:assert/strict";
import test from "node:test";
import { QueryClient } from "@tanstack/react-query";
import { invalidateContracts, invalidateDependencies } from "../src/lib/queryInvalidation.ts";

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
