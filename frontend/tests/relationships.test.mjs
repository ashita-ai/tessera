import assert from "node:assert/strict";
import test from "node:test";
import { matchingRelationships, promotionFor, providerOperation, relationship } from "../src/lib/relationships.ts";

const services = new Map([["c", "web"], ["p", "catalog"]]);
const interfaces = new Map([["public", "Public API"]]);
const base = {
  consumer_service_id: "c", producer_service_id: "p", operation_key: "GET /items",
  source: "static", call_site: "ui/pages/[id]/Item List.tsx:38",
};
const row = (dep = {}, direction = "upstream") => relationship({ ...base, ...dep }, direction, services, interfaces);

test("the same source location explains both directions of a link", () => {
  const up = row();
  const down = row({}, "downstream");
  assert.equal(up.peerName, "catalog");
  assert.equal(down.peerName, "web");
  assert.equal(up.site, base.call_site);
  assert.equal(down.site, base.call_site);
  assert.equal(up.operation, "GET /items");
  assert.equal(row({ producer_service_name: "current" }).peerName, "current");
  assert.equal(row({ consumer_service_name: "current" }, "downstream").peerName, "current");
  assert.equal(row({ call_site: "来源/Books.java:1" }).site, "来源/Books.java:1");
});

test("search never matches hidden values from infrastructure, invalid locations or non-static sources", () => {
  for (const site of [
    "TOKEN=hidden.go:1", "env:HIDDEN", "https://hidden/app.go:1", "/hidden/app.go:1", "../hidden/app.go:1",
    "dir/../hidden/app.go:1", "dir//hidden/app.go:1", "hidden/app.py:0", "hidden/app.py:-1",
    "hidden/app.py", "hidden/deploy.yaml:1", "hidden/app.py:1\n", "hidden/\u202eclient.go:1",
    "hidden?key=123/app.js:3", "hidden@example.org/app.go:1",
  ]) {
    const link = row({ call_site: site });
    assert.equal(link.site, undefined, site);
    assert.deepEqual(matchingRelationships([link], "hidden"), []);
  }
  for (const source of ["declared", "otlp"]) {
    assert.equal(row({ source }).site, undefined);
  }
});

test("an inferred wildcard records uncertainty and a declaration has explicit coverage", () => {
  const uncertain = row({ operation_key: "*", call_site: undefined });
  const declared = row({ operation_key: "*", source: "declared" });
  assert.equal(uncertain.operation, "Operation unknown");
  assert.equal(uncertain.scope, undefined);
  assert.equal(declared.operation, "All operations (*)");
  assert.equal(declared.scope, "All matching interfaces");
  assert.deepEqual(matchingRelationships([uncertain, declared], "all response fields"), [declared]);
  assert.deepEqual(matchingRelationships([uncertain, declared], "*"), [uncertain, declared]);
});

test("the same operation can have distinct declarations per interface", () => {
  const first = row({ source: "declared", interface_id: "public", used_fields: ["discount"] }, "downstream");
  const second = row({ source: "declared", interface_id: "staff", interface_name: "Staff API", used_fields: ["basePrice"] });
  assert.equal(first.scope, "Public API");
  assert.equal(second.scope, "Staff API");
  assert.equal(row({ interface_id: "unknown-1" }).scope, "unknown-1");
  const source = row();
  const rows = [source, first, second];
  assert.equal(matchingRelationships(rows, "  "), rows);
  for (const query of ["STAFF", "Staff API", " basePRICE "]) {
    assert.deepEqual(matchingRelationships(rows, query), [second]);
  }
  assert.deepEqual(matchingRelationships(rows, "get /ITEMS"), rows);
  assert.deepEqual(matchingRelationships(rows, "web"), [first]);
  assert.deepEqual(matchingRelationships(rows, "declared"), [first, second]);
  assert.deepEqual(matchingRelationships(rows, "item list.tsx:38"), [source]);
  assert.deepEqual(matchingRelationships(rows, "missing"), []);
});

test("promotion uses the exact same interface scope in both drift views and either relationship direction", () => {
  const drift = {
    kind: "undeclared_consumer", service_id: "p", consumer_service_id: "c", operation_key: "GET /items",
  };
  for (const scope of [{}, { interface_id: "staff" }, { interface_id: "public" }]) {
    const request = {
      consumer_service_id: "c", producer_service_id: "p", operation_key: "GET /items", ...scope,
    };
    const expected = { status: "available", request };
    assert.deepEqual(promotionFor({ ...drift, ...scope }), expected);
    assert.deepEqual(row({ source: "otlp", ...scope }).promotion, expected);
    assert.deepEqual(row({ source: "otlp", ...scope }, "downstream").promotion, expected);
  }
  assert.equal(promotionFor({ ...drift, kind: "stale_dependency" }), undefined);
  assert.equal(promotionFor({ ...drift, consumer_service_id: undefined }), undefined);
  assert.equal(row({ source: "declared" }).promotion, undefined);
  assert.equal(row({ source: "static" }).promotion, undefined);
});

test("route coverage and promotion issues replace the action and remain searchable", () => {
  const covered = row({ source: "otlp", operation_key: "GET /items/7", declaration_id: "items-template" });
  assert.equal(covered.promotion.status, "covered");
  assert.equal(covered.promotion.request, undefined);
  const issue = "No matching operation on this interface.";
  const blocked = row({ source: "otlp", interface_id: "staff", promotion_issue: issue });
  assert.deepEqual(blocked.promotion, { status: "blocked", message: issue });
  assert.deepEqual(matchingRelationships([blocked, covered], "already declared"), [covered]);
  assert.deepEqual(matchingRelationships([blocked, covered], "NO MATCHING"), [blocked]);
  const drift = {
    kind: "undeclared_consumer", service_id: "p", consumer_service_id: "c", operation_key: "GET /items",
  };
  assert.deepEqual(promotionFor({ ...drift, promotion_issue: issue }), blocked.promotion);
  for (const operation_key of [undefined, "", " ", "*"]) {
    assert.equal(promotionFor({ ...drift, operation_key }).status, "blocked");
    assert.equal(row({ source: "otlp", operation_key }).promotion.status, "blocked");
  }
});

test("provider links use shareable source keys and keep telemetry and declarations out of URLs", () => {
  assert.deepEqual(providerOperation(base), { to: "/services/p?operation=GET%20%2Fitems" });
  for (const key of ["*", ""]) assert.equal(providerOperation({ ...base, operation_key: key }), undefined);
  const call = { ...base, source: "otlp", operation_key: "GET /items/private", interface_id: "public" };
  assert.equal(providerOperation(call), undefined);
  assert.deepEqual(providerOperation({ ...call, contract_operation_key: "GET /items/{id}" }), {
    to: "/services/p", state: { operationQuery: "GET /items/{id}", interfaceId: "public" },
  });
  assert.equal(providerOperation({ ...base, source: "declared" }).to, "/services/p");
  assert.equal(providerOperation({ ...base, operation_key: "GET /items?query" }).to, "/services/p");
});
