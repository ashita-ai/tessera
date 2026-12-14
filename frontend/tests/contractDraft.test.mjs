import assert from "node:assert/strict";
import test from "node:test";
import { contractDraft, toSubmission } from "../src/lib/contractDraft.ts";

const serviceInterface = {
  name: "orders",
  protocol: "grpc",
  compatibility_mode: "full",
  active_contract: {
    raw_spec: "message Order {}",
    guarantees: {
      latency_p95_ms: 100,
      latency_p99_ms: 120,
      availability_pct: 99.92,
      rate_limit_rps: 0,
      auth_scheme: "bearer",
      idempotent: false,
      max_error_rate_pct: 0,
      deprecation_days: 45,
      custom: { region: "west" },
    },
  },
};

test("a spec-only edit preserves interface policy and all guarantees", () => {
  const draft = contractDraft(serviceInterface);
  assert.equal(draft.spec, serviceInterface.active_contract.raw_spec);
  draft.spec += "\nmessage Receipt {}";
  assert.deepEqual(toSubmission(draft), {
    interface_name: "orders",
    protocol: "grpc",
    compatibility_mode: "full",
    raw_spec: draft.spec,
    guarantees: serviceInterface.active_contract.guarantees,
  });
});

test("explicit SLO changes leave unrelated guarantees and the source untouched", () => {
  const draft = contractDraft(serviceInterface);
  draft.auth = "";
  draft.latency = "80.5";
  draft.idempotent = true;
  const { guarantees } = toSubmission(draft);
  assert.equal(guarantees.auth_scheme, undefined);
  assert.equal(guarantees.latency_p99_ms, 80.5);
  assert.equal(guarantees.idempotent, true);
  assert.equal(guarantees.latency_p95_ms, 100);
  assert.equal(serviceInterface.active_contract.guarantees.auth_scheme, "bearer");
});

test("a new interface starts without inherited guarantees", () => {
  assert.equal(toSubmission(contractDraft()).guarantees, undefined);
});
