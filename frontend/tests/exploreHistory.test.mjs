import assert from "node:assert/strict";
import test from "node:test";
import { api, ApiError } from "../src/lib/api.ts";
import {
  filterHistory, hasResponseOrRouteRisk, historyCounts, historyExample, historyFindings, historyMapContext, historyMatchesSession,
} from "../src/lib/exploreHistory.ts";
import { reviewMatchesSession } from "../src/lib/exploreReview.ts";

const latest = "a".repeat(40);
const entry = {
  head_commit: "b".repeat(40), base_commit: "c".repeat(40), committed_at: "2026-03-01T12:00:00Z",
  contract_count: 0, breaking_count: 0, invalid_count: 0, wire_count: 2, wire_issue_count: 1,
  summary: 'Possible JSON key rename "cost" → "price"',
};
const contract = {
  ...entry, head_commit: latest, base_commit: entry.head_commit,
  contract_count: 2, breaking_count: 3, invalid_count: 1, wire_count: 0, wire_issue_count: 0,
  summary: "Breaking contract change in api/catalog.yaml",
};
const history = {
  head_commit: latest, compared_count: 100, incomplete_count: 2,
  truncated: true, entries: [contract, entry],
};

test("recent changes preserve first-parent order and distinguish comparison, file and group counts", () => {
  assert.equal(historyCounts(history), "100 commits compared · 2 shown · 2 incomplete");
  assert.equal(historyCounts({ ...history, entries: [], compared_count: 1, incomplete_count: 0 }), "1 commit compared · 0 shown");
  assert.equal(historyFindings(entry), "2 Go JSON groups · 1 Go scan issue");
  assert.equal(historyFindings(contract), "3 breaking changes · 1 invalid file · 2 contract files");
  assert.equal(filterHistory(history.entries, "  "), history.entries);
  assert.deepEqual(filterHistory(history.entries, "2026-03"), history.entries);
  for (const term of [" PRICE ", "possible", "Go scan", entry.base_commit.slice(0, 12)]) {
    assert.deepEqual(filterHistory(history.entries, term), [entry]);
  }
  assert.deepEqual(filterHistory(history.entries, "catalog"), [contract]);
  assert.deepEqual(filterHistory(history.entries, "unrelated"), []);
  const failed = { ...entry, error: "Missing Git object" };
  assert.deepEqual(filterHistory([failed], "missing"), [failed]);
});

test("history accepts complete Git identities and refuses shifted pinned ranges or abbreviated entries", () => {
  assert.ok(historyMatchesSession(history));
  assert.ok(historyMatchesSession(history, latest));
  assert.ok(historyMatchesSession({ head_commit: "d".repeat(64), entries: [] }));
  assert.equal(historyMatchesSession(history, entry.head_commit), false);
  for (const key of ["head_commit", "base_commit"]) {
    assert.equal(historyMatchesSession({ ...history, entries: [{ ...entry, [key]: entry[key].slice(0, 12) }] }), false);
    assert.equal(reviewMatchesSession({ ...entry, [key]: latest }, entry.base_commit, entry.head_commit), false);
  }
});

test("historical reviews can link projects only for the exact pinned map head", () => {
  assert.equal(historyMapContext(entry).matchesMap, false);
  assert.match(historyMapContext(entry).note, /working tree/);
  assert.equal(historyMapContext(entry, latest).matchesMap, false);
  assert.match(historyMapContext(entry, latest).note, new RegExp(latest.slice(0, 12)));
  assert.equal(historyMapContext(entry, entry.head_commit).matchesMap, true);
});

test("history sends no arguments and a selected review keeps the full SHA when checking routes again", async (t) => {
  const { signal } = new AbortController();
  const requests = [];
  t.mock.method(globalThis, "fetch", async (url, options) => {
    requests.push(url);
    assert.equal(options.method, "POST");
    assert.equal(options.cache, "no-store");
    assert.equal(options.signal, signal);
    assert.equal(options.body, undefined);
    assert.equal(options.headers["X-Tessera-Session"], "current");
    return Response.json(requests.length === 1 ? history : { head_commit: entry.head_commit, base_commit: entry.base_commit });
  });
  assert.deepEqual(await api.exploreHistory(signal, "current"), history);
  for (const routes of [false, true, true]) {
    const report = await api.exploreReview(signal, "current", routes, entry.head_commit);
    assert.ok(reviewMatchesSession(report, entry.base_commit, entry.head_commit));
  }
  const selected = "/api/v1/explore/review?history=" + entry.head_commit;
  assert.deepEqual(requests, ["/api/v1/explore/history", selected, selected + "&routes=true", selected + "&routes=true"]);
});

test("history exposes cancellation and server failures without retries", async (t) => {
  const controller = new AbortController();
  const fetch = t.mock.method(globalThis, "fetch", async (_url, { signal }) => {
    if (signal === controller.signal) {
      return new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason), { once: true }));
    }
    return Response.json({ code: "HISTORY_UNAVAILABLE", error: "No local history." }, { status: 422 });
  });
  await assert.rejects(api.exploreHistory(new AbortController().signal, "current"), (error) => error instanceof ApiError && error.status === 422);
  const pending = api.exploreHistory(controller.signal, "current");
  controller.abort();
  await assert.rejects(pending, { name: "AbortError" });
  assert.equal(fetch.mock.callCount(), 2);
});

test("search provisional hints separately from verified contract breaks", () => {
  const partial = { ...entry, invalid_count: 1, partial_hint_count: 2, wire_count: 0,
    wire_issue_count: 0, summary: "Provisional hint · POST /books · name · maxLength unbounded → 128" };
  assert.equal(historyFindings(partial), "2 provisional hints · 1 invalid file");
  for (const term of ["hint", "post /books", "maxLength", "128"]) {
    assert.deepEqual(filterHistory([partial, contract], term), [partial]);
  }
  assert.deepEqual(filterHistory([partial, contract], "invalid"), [partial, contract]);
  assert.deepEqual(filterHistory([partial, contract], "breaking"), [contract]);
});


test("history exposes searchable warning examples separately from breaks", () => {
  const warning = {
    ...contract, breaking_count: 0, invalid_count: 0, warning_count: 1,
    example: { finding_id: "abc", rule: "REQUEST_PATTERN_CHANGED", operation: "POST /orders", field_path: "currency" },
  };
  assert.equal(historyFindings(warning), "1 warning · 2 contract files");
  assert.equal(historyExample(warning), "request pattern changed · POST /orders · currency");
  assert.equal(historyExample(entry), "");
  for (const term of ["warning", "request_pattern_changed", "PATTERN CHANGED", "/orders", "Currency"]) {
    assert.deepEqual(filterHistory([entry, warning], term), [warning]);
  }
});

test("missing HTTP registrations are searchable independently of contract changes", () => {
  const route = {
    ...entry, wire_count: 0, wire_issue_count: 0, missing_registrations: 1,
    summary: "HTTP registration missing from tracked source",
    example: { rule: "REGISTRATION_MISSING", operation: "GET /health" },
  };
  assert.equal(historyExample(route), "GET /health");
  assert.equal(historyFindings(route), "1 missing registration");
  assert.equal(historyFindings({ ...contract, missing_registrations: 2 }),
    "3 breaking changes · 1 invalid file · 2 contract files · 2 missing registrations");
  for (const term of ["missing registration", "REGISTRATION_MISSING", "/health"]) {
    assert.deepEqual(filterHistory([contract, route], term), [route]);
  }
});

test("HTTP response evidence stays separate from contract and Go struct changes", () => {
  const row = { ...entry, wire_count: 0, wire_issue_count: 0, removed_response_keys: 2, response_maps_unresolved: 1 };
  assert.equal(historyFindings(row), "2 removed response keys · 1 unresolved response");
  assert.deepEqual(filterHistory([row], "unresolved response"), [row]);
});

test("history keeps optional keys searchable separately from removals", () => {
  const row = { ...entry, wire_count: 0, wire_issue_count: 0, response_keys_made_optional: 2 };
  assert.equal(historyFindings(row), "2 newly optional keys");
  assert.deepEqual(filterHistory([row], "newly optional"), [row]);
});

test("find new client reads without counting a removal", () => {
  const row = { ...entry, wire_count: 0, wire_issue_count: 0, new_response_reads: 1 };
  assert.equal(historyFindings(row), "1 new client read");
  assert.deepEqual(filterHistory([row], "new client"), [row]);
});

test("JSON type changes prompt a route comparison on history replay", () => {
  const row = { ...entry, wire_count: 0, wire_issue_count: 0, changed_response_types: 1 };
  assert.equal(historyFindings(row), "1 response type change");
  assert.deepEqual(filterHistory([row], "response type"), [row]);
  assert.ok(hasResponseOrRouteRisk(row));
  assert.equal(hasResponseOrRouteRisk({ ...entry, new_response_reads: 1 }), false);
});
