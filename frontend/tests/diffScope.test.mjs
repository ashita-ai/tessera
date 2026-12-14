import assert from "node:assert/strict";
import test from "node:test";
import { diffScope, scopePage } from "../src/lib/diffScope.ts";

test("shared response warnings keep each distinct operation and nested response path", () => {
  const op = "GET /items/{id}";
  const paths = [200, 404].map((code) => ({ operation: op, path: `${op}.response.${code}.body.kind` }));
  const scope = diffScope({ operation: op, locations: [...paths, paths[0]] });
  assert.equal(scope.operations, 1);
  assert.equal(scope.locations, 2);
  assert.deepEqual(scope.rows, paths);
  assert.deepEqual(scopePage(scope.rows, " 404.Body ", 0).rows, [paths[1]]);
  assert.equal(scopePage(scope.rows, "GET /items/{id}", 0).total, 2);
});

test("shared gRPC and GraphQL types list known operations without inventing response locations", () => {
  for (const affected_operations of [["store.Catalog/List", "store.Catalog/Get"], ["Query.items", "Mutation.createItem"]]) {
    const scope = diffScope({ affected_operations });
    assert.equal(scope.locations, 0);
    assert.deepEqual(scope.rows, affected_operations.map((operation) => ({ operation })));
  }
  assert.deepEqual(diffScope({ path: "Unknown.type" }).rows, []);
});

test("search applies across all pages and returns a bounded slice even after a refresh", () => {
  const affected_operations = Array.from({ length: 4002 }, (_, i) => `Query.field${i}`);
  const { rows } = diffScope({ affected_operations });
  assert.equal(scopePage(rows, "", 0).rows.length, 25);
  const final = scopePage(rows, "", 160);
  assert.equal(final.rows.length, 2);
  const result = scopePage(rows, "FIELD4001", 160);
  assert.equal(result.current, 0);
  assert.deepEqual(result.rows, [{ operation: "Query.field4001" }]);
  assert.equal(scopePage(rows, "missing", 0).total, 0);
});
