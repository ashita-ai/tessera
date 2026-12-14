import assert from "node:assert/strict";
import test from "node:test";
import { matchingOperations, operationGroups, orderedFields } from "../src/lib/operationSearch.ts";

const orders = {
  key: "GET /orders", path: "/orders", summary: "List current orders",
  request_fields: ["page_number"],
  response_fields: ["id", "items", "created_at", "buyer", "seller", "amount", "currency", "currency_code"],
  status_codes: ["200", "409"],
};
const catalog = { key: "GET /catalog", path: "/catalog" };

test("operation search includes status codes, both field lists, paths and summaries", () => {
  const operations = [catalog, orders];
  for (const query of [" 409 ", "200", "page_", "CURRENT", "currency", "/orders"]) {
    assert.deepEqual(matchingOperations(operations, query), [orders]);
  }
  assert.deepEqual(matchingOperations(operations, "GET /catalog"), [catalog]);
  assert.deepEqual(matchingOperations(operations, "404"), []);
  assert.equal(matchingOperations(operations, " "), operations);
});

test("matching fields surface in the preview without losing fields or changing source order", () => {
  const fields = orders.response_fields;
  const result = orderedFields(fields, " CurrEncy ");
  assert.deepEqual(result.slice(0, 2), ["currency", "currency_code"]);
  assert.deepEqual(result.slice(2), fields.slice(0, 6));
  assert.deepEqual(orderedFields(fields, "missing"), fields);
  assert.equal(orderedFields(fields, ""), fields);
  assert.equal(fields[0], "id");
});

test("a provider link isolates the exact key and interface, clearing restores the full catalog", () => {
  const orderLine = { key: "GET /orders/{id}", path: "/orders/{id}" };
  const interfaces = [
    { id: "staff", active_contract: { operations: [orderLine, orders] } },
    { id: "public", active_contract: { operations: [orders, catalog] } },
    { id: "empty" },
  ];
  assert.deepEqual(operationGroups(interfaces, orders.key, true, "public"), {
    groups: [{ iface: interfaces[1], ops: [orders] }], matches: 1, total: 4,
  });
  assert.equal(operationGroups(interfaces, orders.key, true).matches, 2);
  assert.equal(operationGroups(interfaces, orders.key, true, "retired").matches, 0);
  assert.equal(operationGroups(interfaces, orders.key, false).matches, 3);
  assert.equal(operationGroups(interfaces, "409", false).matches, 2);
  assert.equal(operationGroups(interfaces, "", false).groups.length, 3);
});
