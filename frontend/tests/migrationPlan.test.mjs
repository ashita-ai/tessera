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
    service_id: "billing-id",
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

Review in Tessera at https://example.test/changesets/review-123?consumer_id=billing-id`);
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

test("mixed migration evidence distinguishes actual operation matches from possible calls", () => {
  const change = { service_name: "catalog", id: "review" };
  const consumer = {
    service_name: "checkout",
    blocking: true,
    migration_steps: [
      {
        interface_name: "products",
        operation: "GET /items",
        field_path: "price",
        message: "Price removed",
        action: "Use the quoted total.",
        call_site: "client/items.ts:27",
      },
      {
        interface_name: "products",
        operation: "POST /items",
        field_path: "metadata",
        message: "Metadata required",
        action: "Send a metadata object.",
        needs_usage_check: true,
      },
    ],
  };
  const plan = formatMigrationPlan(change, consumer, "https://example.test");
  assert.match(plan, /Before approving, check whether checkout calls each operation/);
  assert.ok(plan.includes("1. [Matched operation] products · GET /items · price\nCall site · client/items.ts:27\nPrice removed\nUse the quoted total."));
  assert.ok(plan.includes("2. [Possible use] products · POST /items · metadata\nMetadata required\nSend a metadata object."));
  assert.equal(plan.match(/Call site/g).length, 1);
});

test("a named call site adds source context without introducing speculative guidance", () => {
  const change = { service_name: "catalog", id: "review" };
  const step = {
    interface_name: "catalog", operation: "GET /items", path: "GET /items",
    message: "Endpoint retired", action: "Switch to the new API.", call_site: "client.go:13",
  };
  const plan = formatMigrationPlan(change, { service_name: "consumer", migration_steps: [step] }, "https://example.test");
  assert.ok(plan.includes("Call site · client.go:13"));
  assert.doesNotMatch(plan, /Possible use|Before approving/);
});
