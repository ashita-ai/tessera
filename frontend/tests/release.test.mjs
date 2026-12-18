import assert from "node:assert/strict";
import test from "node:test";
import { api } from "../src/lib/api.ts";
import { explainEvidence, recordedDecision } from "../src/lib/release.ts";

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
