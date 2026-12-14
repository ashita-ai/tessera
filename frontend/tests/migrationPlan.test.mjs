import assert from "node:assert/strict";
import test from "node:test";
import { api } from "../src/lib/api.ts";
import { formatMigrationPlan, migrationTarget } from "../src/lib/migrationPlan.ts";

test("copied plan contains only this consumer's matched work and a clean review link", () => {
  const step = {
    interface_name: "orders-http",
    operation: "GET /orders/{id}",
    path: "GET /orders/{id}.responses.200.details.currency",
    field_path: "details.currency",
    message: "Currency was removed",
    action: "Test the missing field.",
  };
  const consumer = {
    service_name: "billing",
    owner_team_name: "Finance",
    reason: step.message,
    migration_steps: [step, {
      interface_name: "orders-gql",
      operation: "Order",
      path: "Order.price",
      message: "Price was removed",
      action: "Update queries.",
    }],
  };
  const change = {
    id: "review-123",
    service_name: "orders",
    title: "Retire fields and remove unrelated endpoint",
    affected_services: [consumer, { service_name: "other-caller" }],
    changes: [{ raw_spec: "Internal contract data" }],
  };
  const plan = formatMigrationPlan(change, consumer, "https://example.test/changesets?filter=private");
  assert.equal(plan, `Migration plan for billing (Finance)
Changes to orders

1. orders-http · GET /orders/{id} · details.currency
Currency was removed
Test the missing field.

2. orders-gql · Order · Order.price
Price was removed
Update queries.

Review in Tessera at https://example.test/changesets/review-123`);
});

test("removed endpoints appear once when path and operation coincide", () => {
  const target = migrationTarget({ interface_name: "orders", operation: "GET /old", path: "GET /old" });
  assert.equal(target, "orders · GET /old");
});

test("refresh review posts the web actor and returns the replacement proposal", async (t) => {
  const replacement = { changeset: { id: "new", status: "pending" } };
  t.mock.method(globalThis, "fetch", async (url, options) => {
    assert.equal(url, "/api/v1/changesets/old%2Fid/refresh");
    assert.equal(options.method, "POST");
    assert.deepEqual(JSON.parse(options.body), { actor: "web-ui" });
    return Response.json(replacement, { status: 201 });
  });
  assert.deepEqual(await api.refreshChangeSet("old/id"), replacement);
});

test("a concurrent baseline change surfaces the server's recovery guidance", async (t) => {
  t.mock.method(globalThis, "fetch", async () =>
    Response.json({ code: "CHANGESET_STALE", error: "Merge the latest contract." }, { status: 409 }),
  );
  await assert.rejects(api.refreshChangeSet("old"), /Merge the latest contract/);
});
