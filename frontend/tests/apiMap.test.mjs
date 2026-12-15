import assert from "node:assert/strict";
import test from "node:test";
import { apiMap, filterApi } from "../src/lib/apiMap.ts";

const spec = {
  service_name: "store", rel_path: "api.yaml", interface_id: "external", interface_name: "catalog",
  protocol: "openapi", operation_keys: ["GET /books/{id}", "POST /books"],
};
const match = {
  service_name: "store", operation: spec.operation_keys[0], route: "GET /v1/books/{isbn}",
  location: "server/main.go:10", spec_path: spec.rel_path,
};
const call = {
  consumer: "reader", producer: "store", source: "code:http", operation_key: match.route, evidence: "ui/books.ts:15",
};

test("map links a mounted registration to its specification, caller and exact watch files", () => {
  const { rows, services } = apiMap({
    specs: [spec], route_matches: [match],
    dependencies: [call, { ...call, operation_key: "*" }, { ...call, source: "env", operation_key: "POST /books" }],
  });
  assert.equal(rows.length, 2);
  assert.deepEqual(services, ["reader", "store"]);
  assert.equal(rows[0].interfaceId, "external");
  assert.deepEqual(rows[0].target, {
    service: "store", operation: match.operation, spec_path: "api.yaml", registration_file: "server/main.go",
  });
  assert.equal(rows[1].label, "Spec only");
  assert.deepEqual(rows[1].callers, []);
  assert.deepEqual(filterApi(rows, "reader", "ISBN", false), [rows[0]]);
  assert.deepEqual(filterApi(rows, "store", "books.ts", true), [rows[0]]);
  assert.deepEqual(filterApi(rows, "other", "", false), []);
});

test("unique spec-only RPC calls have source evidence, shared operation keys stay separate", () => {
  const rpc = { ...spec, operation_keys: ["Library.Read"], protocol: "grpc", rel_path: "api.proto" };
  const client = { ...call, source: "code:grpc", operation_key: "Library.Read", evidence: "reader/client.go:2" };
  const scan = { specs: [rpc], dependencies: [client, client, { ...client, evidence: "https://example.org" }] };
  assert.deepEqual(apiMap(scan).rows[0].callers, [{ consumer: "reader", location: "reader/client.go:2" }]);
  scan.specs.push({ ...rpc, interface_id: "other", rel_path: "other.proto" });
  const { rows } = apiMap(scan);
  assert.equal(rows.length, 2);
  assert.ok(rows.every(row => !row.callers.length));
  assert.deepEqual(rows.map(r => r.target.spec_path), ["api.proto", "other.proto"]);
});

test("inferred documents don't duplicate handlers and source watches don't invent a spec", () => {
  const { rows } = apiMap({
    specs: [{ ...spec, rel_path: "inferred:store/openapi.yaml" }, { ...spec, interface_id: undefined }],
    services: [{ name: "store", runtime_needs: {
      exposed_routes: ["GET /books"], route_locations: { "GET /books": "app.py:7" },
    } }],
  });
  assert.equal(rows.length, 1);
  assert.deepEqual(rows[0].target, { service: "store", operation: "GET /books", registration_file: "app.py" });
});
