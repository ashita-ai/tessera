import test from "node:test";
import assert from "node:assert/strict";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { traceExample, lineLabel, parseLocation, referenceTrail, responseDifferences, impactHandoff, traceOptions, tracePage, traceSearch } from "../src/lib/impact.ts";

test("source input is a checkout path and optional one-based line", () => {
  assert.deepEqual(parseLocation(" routes/books.go:12 "), { file: "routes/books.go", line: 12 });
  assert.deepEqual(parseLocation("public api/spec.yaml"), { file: "public api/spec.yaml" });
  assert.deepEqual(parseLocation("packages/@shop/client.ts:3"), { file: "packages/@shop/client.ts", line: 3 });
  for (const bad of ["", "../dir", "absolute/../dir", "//example.org", "/tmp", "a/.git/config", "a:0", "a:-3", "a:", "a:2147483648", "a:22:4", "x?key=token", "é".repeat(129), "user@host/x", "x :1"]) {
    assert.equal(parseLocation(bad), undefined, bad);
  }
});

test("trace links preserve API map filters through calls, registrations and contracts", () => {
  const initial = new URLSearchParams({ view: "api", service: "books", operation: "GET /books/{id}" });
  const caller = new URLSearchParams(traceSearch(initial, "src/app.ts:9"));
  const contract = new URLSearchParams(traceSearch(caller, "public api.yaml:14"));
  assert.equal(caller.get("trace"), "src/app.ts:9");
  assert.equal(contract.get("trace"), "public api.yaml:14");
  contract.delete("trace");
  assert.equal(contract.toString(), initial.toString());
});

test("a later page disappearing after edits cannot produce an inverted range or stale handoff", () => {
  const report = { results: [{}], total_matches: 11 };
  assert.deepEqual(tracePage(report, 10), { start: 11, end: 11, previous: 5, next: undefined });
  assert.equal(tracePage({ results: [], total_matches: 3 }, 5), undefined);
  assert.equal(tracePage({ results: [], total_matches: 0 }, 0).end, 0);
});

test("resubmitting an unchanged coordinate always rereads its current source", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: 25_000 } } });
  const queryKey = ["explore", "impact", "session", { file: "api.py", line: 7 }];
  client.setQueryData(queryKey, "old");
  const observer = new QueryObserver(client, { queryKey, queryFn: async () => "new", ...traceOptions });
  const stop = observer.subscribe(() => {});
  try {
    assert.equal(observer.getCurrentResult().isFetching, true);
    await observer.getCurrentQuery().promise;
    assert.equal(observer.getCurrentResult().data, "new");
    assert.equal(observer.getCurrentResult().isFetchedAfterMount, true);
  } finally {
    stop();
    client.clear();
  }
});

test("show only literal status differences across declarations", () => {
  const a = { responses: ["204", "404"] };
  const b = { responses: ["204", "503", "404"] };
  assert.deepEqual(responseDifferences([a]), []);
  assert.deepEqual(responseDifferences([a, b]), ["503"]);
  assert.deepEqual(responseDifferences([a, b, {}]), ["204", "404", "503"]);
});

test("handoff preserves the input page, commit and coverage", () => {
  const input = { file: "routes.go", line: 14, offset: 5 };
  const result = { commit: "abc", unknowns: ["traffic"] };
  assert.deepEqual(JSON.parse(impactHandoff(input, result)), { request: { name: "tessera_impact", arguments: input }, result });
});

test("trace suggestions use a real caller, registration or standalone API file in that order", () => {
  const contract = { callers: [], target: { spec_path: "catalog/catalog.yaml" } };
  const route = { callers: [], target: {}, location: "server/main.py:7" };
  const caller = { callers: [{location: "../outside.ts"}, {location: "storefront/client.ts:2"}], target: {} };
  assert.equal(traceExample([contract, route, caller]), "storefront/client.ts:2");
  assert.equal(traceExample([contract, route]), "server/main.py:7");
  assert.equal(traceExample([contract]), "catalog/catalog.yaml");
  assert.equal(traceExample([]), undefined);
});

test("response links abbreviate only lines in the caller's own file", () => {
  const origin = "client/api.ts:12";
  assert.equal(lineLabel(origin, "client/api.ts:31"), "Line 31");
  assert.equal(lineLabel(origin, "other/api.ts:31"), "other/api.ts:31");
  assert.equal(lineLabel(origin, "client/api.ts"), "client/api.ts");
  assert.equal(lineLabel(origin, "client/api.ts:0"), "client/api.ts:0");
});

test("reference links switch to the queried sibling only after the referring contract", () => {
  const spec = { path: "svc/api.yaml", reference_lines: [7, 32], sibling_lines: [12] };
  const input = { file: "svc/shared.yaml", line: 3 };
  assert.deepEqual(referenceTrail(spec, input), ["svc/api.yaml:7", "svc/api.yaml:32", "svc/shared.yaml:12"]);
  assert.deepEqual(referenceTrail({ path: spec.path, reference_lines: [9] }, input), ["svc/api.yaml:9"]);
  assert.deepEqual(referenceTrail({ path: spec.path }, input), []);
});
