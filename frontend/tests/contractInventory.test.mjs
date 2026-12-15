import assert from "node:assert/strict";
import test from "node:test";
import { contractInventory, filterInventoryRoutes } from "../src/lib/contractInventory.ts";

const spec = { service_name: "catalog", interface_name: "public", protocol: "openapi", rel_path: "api.yaml" };
const match = {
  service_name: "catalog", route: "GET /v1/items/{sku}", operation: "GET /items/{id}",
  location: "catalog/routes.go:12", spec_path: "api.yaml",
};
const outside = {
  service_name: "catalog", operation: "POST /items", code: "CALLED_ROUTE_UNDOCUMENTED", location: "catalog/routes.go:20",
};
const caller = {
  producer: "catalog", consumer: "checkout", source: "code:http", operation_key: "POST /items", evidence: "ui/cart.ts:5",
};

test("only scanner-confirmed routes count as matched or outside, preserving registration vs operation", () => {
  const scan = {
    specs: [spec, { ...spec, interface_name: "private", rel_path: "admin.yaml" }],
    services: [{ name: "catalog", runtime_needs: {
      exposed_routes: [match.route, outside.operation, "GET /private", "GET /metrics"],
      route_locations: { "GET /private": "catalog/internal.go:10" },
    } }],
    route_matches: [match],
    implementation_findings: [outside, { ...outside, code: "UNDOCUMENTED_ROUTE", operation: "DELETE /items" }],
    dependencies: [
      { ...caller, operation_key: "GET /v1/items/{itemID}", evidence: "ui/show.ts:1" },
      caller, caller, { ...caller, evidence: "ui/cart.ts:8" },
    ],
  };
  const original = structuredClone(scan);
  const { contracts, counts, routes } = contractInventory(scan);
  assert.deepEqual(scan, original);
  assert.deepEqual(counts, { matched: 1, outside: 2, unverified: 2, withCallers: 2, outsideWithCallers: 1 });
  assert.equal(contracts.find(c => c.interface_name === "private").matched, 0);
  assert.equal(contracts.find(c => c.interface_name === "public").matched, 1);
  assert.equal(routes[0].spec, undefined, "no spec assignment for a finding across multiple interfaces");
  assert.equal(routes[0].operation, "POST /items");
  assert.deepEqual(routes[0].callers.map(c => c.location), ["ui/cart.ts:5", "ui/cart.ts:8"]);
  assert.equal(routes[1].registration, match.route);
  assert.equal(routes[1].operation, match.operation);
  assert.equal(routes[1].callers.length, 1);
  assert.equal(routes.find(r => r.registration === "GET /private").location, "catalog/internal.go:10");
});

test("declarations, SDK copies, unscoped and ambiguous calls are not caller evidence", () => {
  const routes = [
    { ...match, route: "GET /items/{id}" }, { ...match, route: "GET /items/{code}" },
  ];
  const { counts } = contractInventory({
    route_matches: routes, implementation_findings: [outside],
    dependencies: [
      { ...caller, source: "code:client-snapshot" },
      { ...caller, source: "tessera.yaml" },
      { ...caller, evidence: "https://example.org/ui/cart.ts:2" },
      { ...caller, evidence: "" },
      { ...caller, producer: "other" },
      { ...caller, operation_key: "*" },
      { ...caller, operation_key: "GET /items" },
      { ...caller, operation_key: "GET /items/{other}" },
      { ...caller, operation_key: "GET /v1/items/{code}" },
    ],
  });
  assert.equal(counts.withCallers, 0);
});

test("filter by registration, handler, contract or caller with coverage and evidence filters", () => {
  const { routes } = contractInventory({
    route_matches: [match], implementation_findings: [outside], dependencies: [caller],
  });
  for (const query of ["GET /v1", "{id}", "catalog/routes.go:12", "api.YAML"]) {
    assert.equal(filterInventoryRoutes(routes, query, "matched", false).length, 1);
  }
  for (const query of [" checkout ", "cart.TS:5"]) {
    assert.equal(filterInventoryRoutes(routes, query, "outside", true).length, 1);
    assert.equal(filterInventoryRoutes(routes, query, "matched", false).length, 0);
  }
  assert.equal(filterInventoryRoutes(routes, "", "all", true).length, 1);
  assert.equal(filterInventoryRoutes(routes, "catalog", "all", false).length, 2);
});

test("scope file attribution to the provider and withhold ambiguous service links", () => {
  const draft = { ...spec, service_name: "billing", rel_path: "inferred:billing/openapi.yaml" };
  const scan = {
    specs: [spec, draft, { ...spec, service_name: "shipping" }],
    client_snapshots: [{ consumer: "app", producer: "catalog", producer_path: spec.rel_path, rel_path: "sdk/api.yaml" }],
    implementation_findings: [
      { code: "INVALID_OPENAPI", service_name: "shipping", spec_path: spec.rel_path },
      { code: "ROUTE_PREFIX_UNVERIFIED", service_name: "catalog", spec_path: spec.rel_path },
    ],
  };
  const graph = { nodes: [{ name: "billing", id: "one" }, { name: "catalog", id: "two" }, { name: "catalog", id: "three" }] };
  const { contracts: [catalog, shipping, billing], checks } = contractInventory(scan, graph);
  assert.equal(checks.length, 2);
  assert.equal(catalog.provider, undefined);
  assert.equal(catalog.skipped, false);
  assert.equal(catalog.copies.length, 1);
  assert.equal(shipping.copies.length, 0);
  assert.equal(shipping.skipped, true);
  assert.equal(billing.provider.id, "one");
  assert.equal(billing.inferred, true);
  assert.deepEqual(contractInventory({}).routes, []);
});
