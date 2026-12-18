import assert from "node:assert/strict";
import test from "node:test";
import { api } from "../src/lib/api.ts";
import { checkStatus, compareArtifacts, compareConsumerCommits, contractDecision, explainEvidence, explainHold, recordedDecision, testedArtifacts, testedCommits } from "../src/lib/release.ts";

test("a rolling deployment needs every supplied commit in every signed report", () => {
  const old = "1".repeat(40), current = "2".repeat(40), future = "3".repeat(64);
  const record = commits => ({ statement: { type: "tessera.consumer-check.passed/v2", consumer_commits: commits } });
  const checks = [record([old, current, future]), record([current, future])];
  assert.equal(compareConsumerCommits(checks, "   "), null);
  assert.deepEqual(compareConsumerCommits(checks, [current, future, current].join(", ")), { invalid: false, total: 2, missing: [] });
  assert.deepEqual(compareConsumerCommits(checks, current + "\n" + old), { invalid: false, total: 2, missing: [old] });
  assert.deepEqual(compareConsumerCommits([], current).missing, [current]);
  assert.deepEqual(testedCommits({ statement: { type: "tessera.consumer-check.passed/v1", consumer_commits: [old] } }), []);
  for (const bad of [undefined, old, [current, old], [old, old], ["a".repeat(8)], ["0".repeat(40)]]) {
    assert.deepEqual(testedCommits(record(bad)), []);
  }
  for (const bad of [old.slice(0, 8), current + " main", "0".repeat(40), "A".repeat(40)]) {
    assert.ok(compareConsumerCommits(checks, bad).invalid);
  }
});

test("history keeps an automatic publication distinct from a later registry hold", async (t) => {
  const contract = "first/1";
  const ref = { id: "publication", sha256: "saved" };
  const doc = {
    id: ref.id, version: 1, phase: "published", decision: "automatic",
    obligations: [], evidence: { rows: [] }, service_id: "store", environment: "stage",
    interfaces: [{ contract_id: contract }, { contract_id: "second" }],
  };
  const raw = JSON.stringify({ ...ref, document: doc });
  const status = {
    receipt: ref, service_id: "store", environment: "stage", decision: "automatic",
    interfaces: 2, contract_id: contract, checked_at: "2026-01-01T00:00:00Z", current: false,
    reassessed: false, holds: [{ code: "superseded", active_contract_id: "replacement" }],
  };
  const calls = [];
  t.mock.method(globalThis, "fetch", async (path, init) => {
    calls.push([path, init.cache]);
    return path.endsWith("-status") ? Response.json(status) : new Response(raw);
  });
  const record = contractDecision(await api.getContractReceipt(contract), contract);
  assert.deepEqual(record, { receipt: ref, doc });
  assert.throws(() => contractDecision(raw, "other"));
  assert.throws(() => contractDecision(raw.replace("published", "proposed"), contract));
  const live = checkStatus(await api.getReleaseStatus(contract), contract, ref, doc);
  assert.deepEqual(calls, [["/api/v1/contracts/first%2F1/release", undefined], ["/api/v1/contracts/first%2F1/release-status", "no-store"]]);
  assert.match(explainHold(live.holds[0].code), /newer/);
  assert.equal(explainHold("__proto__"), "Review required");
  const ok = { ...status, current: true, reassessed: true, holds: [] };
  assert.equal(checkStatus(ok, contract, ref, doc).current, true);
  for (const change of [{ contract_id: "second" }, { environment: "production" }, { service_id: "other" },
    { checked_at: "" }, { decision: "approved" }, { receipt: { id: ref.id, sha256: "changed" } }, { interfaces: 1 },
    { reassessed: false }, { holds: status.holds }, { holds: null }, { current: false }]) {
    assert.throws(() => checkStatus({ ...ok, ...change }, contract, ref, doc));
  }
});

test("release export preserves bytes and rejects the wrong decision or review", async (t) => {
  const ref = { id: "receipt/1", sha256: "saved" };
  const doc = {
    id: ref.id, version: 1, changeset_id: "change", phase: "published", decision: "approved",
    obligations: [], evidence: { rows: null },
  };
  const raw = JSON.stringify({ ...ref, document: doc }).replace("null", '[{"observed_calls":9007199254740993}]') + "\n";
  t.mock.method(globalThis, "fetch", async (path) => {
    assert.equal(path, "/api/v1/releases/receipt%2F1");
    return new Response(raw);
  });
  const exported = await api.getReceipt(ref.id);
  assert.equal(exported, raw);
  assert.equal(recordedDecision(exported, ref, "change", true).decision, "approved");
  for (const args of [
    [ref, "change", false], [ref, "other", true],
    [{ ...ref, sha256: "other" }, "change", true], [{ ...ref, id: "other" }, "change", true],
  ]) {
    assert.throws(() => recordedDecision(exported, ...args));
  }
  assert.throws(() => recordedDecision(raw.replace("approved", "pending"), ref, "change", true));
});

test("the evidence captions keep inference, declarations and traffic distinct", () => {
  assert.match(explainEvidence({ disposition: "candidate_callers" }).label, /unconfirmed/);
  assert.match(explainEvidence({ disposition: "verify_usage" }).label, /unknown/);
  const excluded = explainEvidence({ disposition: "projection_excluded", used_fields: ["id"], excluded_fields: ["currency"] });
  assert.match(excluded.detail, /Uses id.*Excluded currency/);
  assert.equal(explainEvidence({ disposition: "__proto__" }).label, "Unclassified evidence");
});

test("compare each recorded build as a set, keeping older checks separate", () => {
  const api = "api=sha256:" + "3".repeat(64);
  const web = "web=sha256:" + "4".repeat(64);
  const old = "api=sha256:" + "5".repeat(64);
  const reader = "6".repeat(40);
  const record = (...pins) => ({ statement: {
    type: "tessera.consumer-check.passed/v3", producer_artifacts: pins, consumer_commits: [reader],
  } });
  const pass = record(api, web);
  assert.deepEqual(testedArtifacts(pass), [api, web]);
  assert.deepEqual(testedCommits(pass), [reader]);
  assert.deepEqual(testedArtifacts(record(web, api)), []);
  assert.deepEqual(testedCommits(record(api, old)), []);
  assert.deepEqual(testedArtifacts({ statement: { ...pass.statement, type: "tessera.consumer-check.passed/v2" } }), []);
  assert.equal(compareArtifacts([pass], " "), null);
  for (const bad of [api + " " + old, "api=latest", "api=sha256:" + "0".repeat(64), web.toUpperCase()]) {
    assert.deepEqual(compareArtifacts([pass], bad), { invalid: true });
  }
  const input = web + "\n" + api;
  assert.deepEqual(compareArtifacts([pass], input), { invalid: false, matched: 1, total: 1, differences: [] });
  assert.deepEqual(compareArtifacts([pass, record(old, web)], input), { invalid: false, matched: 1, total: 2, differences: ["api"] });
  assert.deepEqual(compareArtifacts([record(api), record(web)], input), { invalid: false, matched: 0, total: 2, differences: ["api", "web"] });
  assert.deepEqual(compareArtifacts([pass], api), { invalid: false, matched: 0, total: 1, differences: ["web"] });
});
