import assert from "node:assert/strict";
import test from "node:test";
import {
  importWatches, matchesWatchPreview, saveWatch, serviceWatchTargets, slackVariable, validDestination, validTarget,
  watchJSON, watchModeHelp, watchSizeLimit, watchTarget,
} from "../src/lib/operationWatches.ts";

const route = {
  provider: "catalog", registration: "GET /v1/items/{id}", operation: "GET /items/{sku}",
  coverage: "matched", spec: "api/catalog.yml", location: "src/api/routes.go:12",
};
const watch = { ...watchTarget(route), destination: "web-shop", mode: "any" };
const rpc = { service: "users", operation: "Users/GetUser", spec_path: "users.proto" };

test("watch descriptions distinguish source-only hints, specs and broad file edits", () => {
  const source = { ...watch, spec_path: undefined };
  assert.match(watchModeHelp("any", source), /caller line/);
  assert.doesNotMatch(watchModeHelp("any", watch), /caller line/);
  assert.match(watchModeHelp("any", watch), /undetected/);
  assert.match(watchModeHelp("source", watch), /registration file/);
  assert.doesNotMatch(watchModeHelp("any", rpc), /handler|registration|JSON/i);
});

test("catalog watches preserve matched contract keys, omitting unrelated and inferred spec paths", () => {
  assert.deepEqual(watchTarget(route), {
    service: "catalog", operation: "GET /items/{sku}", spec_path: "api/catalog.yml", registration_file: "src/api/routes.go",
  });
  for (const override of [{ coverage: "outside" }, { coverage: "unverified" }, { spec: "inferred:catalog/api.yaml" }]) {
    assert.deepEqual(watchTarget({ ...route, ...override }), {
      service: "catalog", operation: "GET /items/{sku}", registration_file: "src/api/routes.go",
    });
  }
  assert.ok(validTarget(rpc));
  assert.ok(validTarget({ service: "authors", operation: "Query.author", spec_path: "schema.graphql" }));
  assert.ok(validTarget({ ...watch, spec_path: undefined }));
  assert.throws(() => saveWatch([], { ...rpc, destination: "books", mode: "source" }));
});

test("destinations are names only and map to CI variables", () => {
  for (const value of ["a", "z-9", "a".repeat(32)]) assert.equal(validDestination(value), true);
  for (const value of ["", "a".repeat(33), " Ops", "9-ops", "a\n", "ops room", "ops_team", "https://example.com"]) {
    assert.equal(validDestination(value), false, value);
  }
  assert.equal(slackVariable("web-shop-1"), "TESSERA_SLACK_WEB_SHOP_1");
});

test("reject invalid watch scopes and overlong UTF-8 fields before preview or export", () => {
  for (const path of [".", "/api.yaml", "../spec.json", "spec/./api", "a//b", "C:\\api.yml", "a:b", "a?b", "á".repeat(513)]) {
    assert.equal(validTarget({ ...rpc, spec_path: path }), false);
  }
  for (const operation of ["*", "GET /abc?x=1", "GET /abc#x", "GET /abc*def", "GET https://example.com", "GET \n", "á".repeat(251)]) {
    assert.equal(validTarget({ ...rpc, operation }), false);
  }
  assert.equal(validTarget({ service: "x", operation: "POST /" }), false);
  assert.equal(validTarget({ ...rpc, service: "á".repeat(101) }), false);
  assert.equal(validTarget({ ...rpc, service: "á".repeat(100), operation: "é".repeat(250) }), true);
});

test("the operation and destination key includes spec scope but excludes mode and source file", () => {
  const saved = saveWatch([], watch);
  assert.throws(() => saveWatch(saved, { ...watch, mode: "source" }), /already watches/);
  assert.throws(() => saveWatch(saved, { ...watch, registration_file: "other.go" }));
  assert.equal(saveWatch(saved, { ...watch, spec_path: "v2/api.yaml" }).length, 2);
  const two = saveWatch(saved, { ...watch, destination: "ops" });
  assert.equal(two.length, 2);
  assert.throws(() => saveWatch(two, { ...watch, destination: "ops" }, watch));
  const edited = saveWatch(two, { ...watch, mode: "breaking" }, watch);
  assert.equal(edited[0].mode, "breaking");
  assert.equal(two[0].mode, "any");
  assert.equal(edited[1], two[1]);
});

test("watch JSON round-trips and merges atomically without silently replacing destinations", () => {
  const other = { ...rpc, destination: "sales", mode: "breaking" };
  const first = [watch];
  const text = watchJSON([watch, other]);
  assert.deepEqual(JSON.parse(text), { version: 1, watches: [watch, other] });
  assert.deepEqual(importWatches(text, first), [watch, other]);
  assert.deepEqual(importWatches(watchJSON([{ ...other, registration_file: "" }]), []), [other]);
  assert.deepEqual(importWatches(text, []), [watch, other]);
  assert.throws(() => importWatches(watchJSON([other, { ...watch, mode: "source" }]), first));
  assert.deepEqual(first, [watch]);
  const limit = Array.from({ length: 100 }, (_, i) => ({ ...watch, destination: "team-" + i }));
  assert.deepEqual(importWatches(watchJSON(limit), []), limit);
  assert.throws(() => importWatches(watchJSON(limit), first));
  assert.throws(() => saveWatch(limit, watch));
});

test("import never forwards unknown fields or values from untrusted JSON", () => {
  for (const text of [
    "invalid", "null", "[]", " ".repeat(watchSizeLimit + 1), watchJSON([]),
    JSON.stringify({ version: 2, watches: [watch] }), JSON.stringify({ version: 1, watches: [watch], webhook: "extra" }),
    ...[null, false, [], {}, { ...watch, mode: "constructor" }, { ...watch, destination: [] },
        { ...watch, callback: "extra" }, { ...watch, spec_path: "dir/../config" }, { ...watch, registration_file: null }]
      .map(item => watchJSON([item])),
  ]) assert.throws(() => importWatches(text, []));
});

test("preview requires the active Git range and the exact watches requested", () => {
  const report = { base_commit: "one", results: [{ watch, status: "changed" }] };
  const pinned = { ...report, head_commit: "two" };
  assert.ok(matchesWatchPreview(report, [watch], "HEAD"));
  assert.ok(matchesWatchPreview(pinned, [watch], "one", "two"));
  assert.equal(matchesWatchPreview(report, [watch], "one", "two"), false);
  assert.equal(matchesWatchPreview(pinned, [watch], "HEAD"), false);
  assert.equal(matchesWatchPreview(pinned, [watch], "other", "two"), false);
  assert.equal(matchesWatchPreview(pinned, [watch], "one", "other"), false);
  assert.equal(matchesWatchPreview(report, [{ ...watch, mode: "breaking" }], "HEAD"), false);
  assert.equal(matchesWatchPreview({ ...report, results: [] }, [watch], "HEAD"), false);
});

const file = {
  service_name: "catalog", protocol: "openapi", interface_id: "public", operation_keys: [route.operation],
  rel_path: route.spec,
};
const match = {
  service_name: file.service_name, spec_path: file.rel_path, operation: route.operation,
  route: route.registration, location: route.location,
};

test("service operations use exact interface and operation keys, including spec-only and gRPC", () => {
  const scan = {
    specs: [
      file,
      { ...file, interface_id: "private", rel_path: "private.yml" },
      { ...file, interface_id: "grpc", protocol: "grpc", rel_path: rpc.spec_path, operation_keys: [rpc.operation] },
      { ...file, interface_id: "other", service_name: "vendor" },
    ],
    route_matches: [match, { ...match, service_name: "vendor", location: "other/file.go:3" }],
  };
  const targets = serviceWatchTargets(scan, "catalog");
  assert.deepEqual(targets.get("public").get(route.operation), watchTarget(route));
  assert.equal(targets.get("public").get(route.registration), undefined);
  assert.equal(targets.get("public").get("PATCH /local-edit"), undefined);
  assert.deepEqual(targets.get("private").get(route.operation), {
    service: "catalog", operation: route.operation, spec_path: "private.yml",
  });
  assert.deepEqual(targets.get("grpc").get(rpc.operation), { ...rpc, service: "catalog" });
  assert.equal(targets.get("other"), undefined);
});

test("inferred specs use only the provider's scanned registration", () => {
  const inferred = { ...file, rel_path: "inferred:catalog/openapi.yaml" };
  const service = { name: "catalog", runtime_needs: { route_locations: { [route.operation]: "catalog/start.go:44" } } };
  const scan = { specs: [inferred], services: [service] };
  assert.deepEqual(serviceWatchTargets(scan, "catalog").get(file.interface_id).get(route.operation), {
    service: "catalog", operation: route.operation, registration_file: "catalog/start.go",
  });
  assert.equal(serviceWatchTargets({ ...scan, services: [] }, "catalog").size, 0);
  assert.equal(serviceWatchTargets({ ...scan, services: [service, service] }, "catalog").size, 0);
});

test("no service watch target for unlinked or ambiguous scan entries", () => {
  for (const snapshot of [
    { specs: [{ ...file, interface_id: undefined }] },
    { specs: [{ ...file, operation_keys: undefined }] },
    { specs: [file, { ...file, rel_path: "different.yml" }] },
    { specs: [file], route_matches: [match, { ...match, location: "other.go:12" }] },
  ]) assert.equal(serviceWatchTargets(snapshot, "catalog").size, 0);
});
