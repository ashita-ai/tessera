import assert from "node:assert/strict";
import test from "node:test";
import { declaredDependency, dependencyDraft, dependencyOperations } from "../src/lib/dependencyDraft.ts";

const read = "GET /items/{id}";
const catalog = dependencyOperations([
  { name: "mobile", active_contract: { operations: [{ key: read, response_fields: ["id"] }] } },
  { name: "public", active_contract: { operations: [
    { key: read, response_fields: ["id", "price"] }, { key: "Query.item" }, { key: "/shop.Items/Get" },
  ] } },
  { name: "draft" },
]);
const draft = (operation, fields, ops = catalog) => dependencyDraft("app", "api", operation, ops, fields);

test("operation options use exact active keys across protocols, merging shared response hints", () => {
  assert.deepEqual([...catalog.keys()], [read, "Query.item", "/shop.Items/Get"]);
  assert.deepEqual(catalog.get(read).interfaces, ["mobile", "public"]);
  assert.deepEqual([...catalog.get(read).fields], ["id", "price"]);
  assert.equal(draft("GET /item/{id}", ""), null);
  assert.equal(draft("get /items/{id}", ""), null);
  assert.equal(draft("/shop.Items/Get", "").operation_key, "/shop.Items/Get");
  assert.equal(draft("*", "").operation_key, "*");
});

test("custom operations require a producer without an active operation list", () => {
  const none = dependencyOperations([{ name: "draft" }]);
  assert.equal(draft("  read topic  ", "", none).operation_key, "read topic");
  assert.equal(draft("*", "", none).operation_key, "*");
  assert.equal(draft("  ", "", none), null);
  assert.equal(dependencyDraft("app", "", "*", none, ""), null);
  assert.equal(dependencyDraft("app", "app", "*", none, ""), null);
});

test("clearing fields sends an explicit empty list and never changes interface or version", () => {
  assert.deepEqual(JSON.parse(JSON.stringify(draft(read, "  "))), {
    consumer_service_id: "app", producer_service_id: "api", operation_key: read,
    source: "declared", used_fields: [],
  });
  assert.deepEqual(draft(read, "id, items.price, id").used_fields, ["id", "items.price"]);
  for (const invalid of [",", "  , ,", ",id", "id,,price", "id, "]) {
    assert.equal(draft(read, invalid), null);
  }
});

test("prefill only uses the matching declared consumer, producer and operation", () => {
  const existing = { source: "declared", consumer_service_id: "app", producer_service_id: "api",
    operation_key: read, used_fields: ["price"] };
  const others = ["otlp", "static"].map((source) => ({ ...existing, source }));
  others.push({ ...existing, consumer_service_id: "other" }, { ...existing, producer_service_id: "other" },
    { ...existing, operation_key: "*" });
  assert.equal(declaredDependency(others, "app", "api", read), undefined);
  assert.equal(declaredDependency([...others, existing], "app", "api", read), existing);
});

test("same operation on two interfaces keeps separate drafts and edit targets", () => {
  const row = { source: "declared", consumer_service_id: "app", producer_service_id: "api", operation_key: read };
  const mobile = { ...row, interface_id: "mobile", used_fields: ["id"] };
  const web = { ...row, interface_id: "web", used_fields: ["price"] };
  const rows = [mobile, web];
  assert.equal(declaredDependency(rows, "app", "api", read), undefined);
  assert.equal(declaredDependency([...rows, row], "app", "api", read), row);
  assert.equal(declaredDependency(rows, "app", "api", read, "web"), web);
  assert.equal(declaredDependency(rows, "app", "api", read, "mobile"), mobile);
  assert.deepEqual(dependencyDraft("app", "api", read, catalog, "id", "mobile"), mobile);
});
