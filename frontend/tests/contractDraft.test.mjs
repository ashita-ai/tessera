import assert from "node:assert/strict";
import test from "node:test";
import {
  contractDraft, toSubmission, checkRequest, checkedPublishInput, publishDecision,
  contractFileTypes, uploadProtocol, editedInterfaces, latestDraft, mergeDraft,
} from "../src/lib/contractDraft.ts";

const serviceInterface = {
  id: "orders",
  name: "orders",
  protocol: "grpc",
  compatibility_mode: "full",
  active_contract: {
    id: "v1-id",
    version: "1.0.0",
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
    expected_contract_id: "v1-id",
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
  assert.equal(toSubmission(contractDraft()).expected_contract_id, "");
});

test("file input and protocol detection agree on supported contract extensions", () => {
  for (const [protocol, suffixes] of [
    ["graphql", [".graphql", ".graphqls", ".gql"]],
    ["grpc", [".proto"]],
    ["openapi", [".yaml", ".yml", ".json"]],
  ]) {
    for (const ext of suffixes) {
      assert.ok(contractFileTypes.split(",").includes(ext));
      assert.equal(uploadProtocol("path.to.API" + ext.toUpperCase(), ""), protocol);
    }
  }
  const bundle = { tessera_protobuf: 1, root: "main.proto", source: "", imports: { "amount.proto": "" } };
  assert.equal(uploadProtocol("main.json", JSON.stringify(bundle)), "grpc");
});

test("discard protection covers all drafts and respects reverting an edit", () => {
  const saved = { ...serviceInterface, id: "orders" };
  const drafts = { orders: contractDraft(saved), "": contractDraft() };
  assert.deepEqual(editedInterfaces(drafts), []);
  drafts.orders.latency = "";
  drafts[""].spec = "type Query { order: String }";
  assert.deepEqual(editedInterfaces(drafts), ["orders", ""]);
  drafts.orders.latency = "120";
  assert.deepEqual(editedInterfaces(drafts), [""]);
  drafts.orders.spec += "message Changed {}";
  assert.deepEqual(editedInterfaces(drafts), ["orders", ""]);
});

const metadata = { title: "Improve response time", sourceRef: "preview" };

test("a slow check cannot authorize a changed draft, updated metadata or another interface", () => {
  const draft = contractDraft(serviceInterface);
  const check = checkRequest(draft, metadata);
  const result = { check_token: "token-1" };
  assert.equal(check.input.interfaces[0].expected_contract_id, "v1-id");
  for (const changed of [
    checkRequest(draft, { ...metadata, title: "updated" }),
    checkRequest(draft, { ...metadata, sourceRef: "other" }),
    checkRequest({ ...draft, auth: "" }, metadata),
    checkRequest(contractDraft(), metadata),
  ]) assert.equal(checkedPublishInput(changed, check, result), undefined);
  for (const response of [undefined, {}, { check_token: " " }]) {
    assert.equal(checkedPublishInput(check, check, response), undefined);
  }
  assert.deepEqual(checkedPublishInput(check, check, result), { ...check.input, check_token: "token-1" });
});

function revision(id, guarantees, raw_spec = "message Order {}", mode = "full") {
  return {
    ...serviceInterface,
    active_contract_id: id,
    compatibility_mode: mode,
    active_contract: { id, version: id, raw_spec, guarantees },
  };
}

test("a stale recheck pins the latest contract and preserves every untouched value, even hidden guarantees", () => {
  const original = revision("v1", {
    latency_p99_ms: 150, latency_p95_ms: 120, availability_pct: 99, auth_scheme: "bearer",
    idempotent: true, deprecation_days: 14, custom: { retention_days: 30 },
  });
  const draft = { ...contractDraft(original), latency: "100" };
  const oldCheck = checkRequest(draft, metadata);
  const latest = revision("v2", {
    latency_p99_ms: 150, latency_p95_ms: 95, rate_limit_rps: 0, auth_scheme: "mtls",
    idempotent: false, max_error_rate_pct: 0, custom: { retention_days: 60, regions: ["west"] },
  }, "message Order { string currency = 1; }", "forward");
  const snapshot = latestDraft(draft, [latest]);
  const { resolved, conflicts } = mergeDraft(draft, snapshot);
  assert.deepEqual(conflicts, []);
  assert.equal(resolved.spec, latest.active_contract.raw_spec);
  assert.equal(resolved.mode, "forward");
  assert.equal(resolved.availability, "");
  const recheck = checkRequest(resolved, metadata);
  const request = recheck.input.interfaces[0];
  assert.equal(request.expected_contract_id, "v2");
  assert.equal(request.raw_spec, latest.active_contract.raw_spec);
  assert.equal(request.compatibility_mode, "forward");
  assert.deepEqual(request.guarantees, { ...latest.active_contract.guarantees, latency_p99_ms: 100 });
  assert.equal(checkedPublishInput(recheck, oldCheck, { check_token: "stale" }), undefined);
  const current = checkRequest(resolved, metadata);
  assert.deepEqual(checkedPublishInput(current, recheck, { check_token: "fresh" }), { ...recheck.input, check_token: "fresh" });
  assert.equal(draft.baseId, "v1");
  assert.equal(draft.baseline.custom.retention_days, 30);
  assert.equal(latest.active_contract.guarantees.latency_p99_ms, 150);
});

test("overlapping guarantees, policy and specification require individual choices before rechecking", () => {
  const draft = {
    ...contractDraft(revision("v1", { latency_p99_ms: 150, idempotent: true, auth_scheme: "mtls" })),
    latency: "100", auth: "", idempotent: false, mode: "forward", spec: "message Draft {}",
  };
  const latest = revision("v2", { latency_p99_ms: 95, auth_scheme: "bearer", custom: { retention_days: 60 } },
    "message Active {}", "backward");
  const snapshot = latestDraft(draft, [latest]);
  const unresolved = mergeDraft(draft, snapshot);
  assert.deepEqual(unresolved.conflicts, ["spec", "mode", "latency", "auth", "idempotent"]);
  assert.equal(unresolved.resolved, undefined);
  const choices = { latency: "draft", mode: "latest", auth: "draft", idempotent: "draft" };
  assert.equal(mergeDraft(draft, snapshot, choices).resolved, undefined);
  const active = mergeDraft(draft, snapshot, { ...choices, spec: "latest" }).resolved;
  assert.equal(active.spec, latest.active_contract.raw_spec);
  assert.equal(active.mode, latest.compatibility_mode);
  assert.deepEqual(toSubmission(active).guarantees, {
    latency_p99_ms: 100, custom: { retention_days: 60 }, idempotent: false,
  });
  const mine = mergeDraft(draft, snapshot, { ...choices, spec: "draft", latency: "latest" }).resolved;
  assert.equal(mine.spec, draft.spec);
  assert.equal(mine.latency, "95");
  // Subsequent publishes must still compare against v2, even if the first
  // choice kept our specification. A third edit creates a fresh conflict.
  const newer = latestDraft(mine, [revision("v3", latest.active_contract.guarantees, "message Newest {}", "backward")]);
  assert.deepEqual(mergeDraft(mine, newer).conflicts, ["spec"]);
});

test("independent spec edits preserve guarantee removal, and identical edits do not cause conflicts", () => {
  const draft = { ...contractDraft(serviceInterface), spec: "message Local {}", latency: "100.00" };
  const snapshot = latestDraft(draft, [revision("v2", { latency_p99_ms: 100 })]);
  const { resolved, conflicts } = mergeDraft(draft, snapshot);
  assert.deepEqual(conflicts, []);
  assert.equal(resolved.spec, draft.spec);
  assert.deepEqual(toSubmission(resolved).guarantees, { latency_p99_ms: 100 });
  const matching = latestDraft(resolved, [revision("v3", undefined, draft.spec)]);
  const aligned = mergeDraft(resolved, matching).resolved;
  assert.equal(toSubmission(aligned).guarantees, undefined);
  assert.deepEqual(editedInterfaces({ orders: aligned }), []);
});

test("stale rechecks reject missing, incomplete or replaced interfaces without dropping the draft", () => {
  const draft = { ...contractDraft(serviceInterface), latency: "100" };
  for (const latest of [
    [], [{ ...serviceInterface, id: "replacement" }], [{ ...serviceInterface, protocol: "graphql" }],
    [{ ...serviceInterface, active_contract: undefined }], [{ ...serviceInterface, active_contract_id: "different" }],
  ]) assert.throws(() => latestDraft(draft, latest));
  const created = { ...contractDraft(), name: "orders", protocol: "grpc", spec: draft.spec };
  assert.throws(() => latestDraft(created, [serviceInterface]), /created/);
  const retry = mergeDraft(created, latestDraft(created, [])).resolved;
  assert.deepEqual(toSubmission(retry), toSubmission(created));
  assert.equal(draft.latency, "100");
});

test("the publish action distinguishes immediate breaking releases from consumer reviews", () => {
  const result = { changes: [{ diff: { is_breaking: true } }] };
  assert.equal(publishDecision({ ...result, requires_proposal: true }, "backward").action, "Open Breaking ChangeSet");
  const compatible = { changes: [{ diff: { is_breaking: false } }], requires_proposal: true };
  assert.equal(publishDecision(compatible, "backward").action, "Open Consumer Review");
  assert.equal(publishDecision(compatible, "none").badge, "Consumer approval required");
  assert.equal(publishDecision(result, "backward").action, "Publish Breaking Change");
  assert.equal(publishDecision({ changes: [], missing_baselines: ["orders"] }, "backward").action, "Publish First Contract");
  assert.equal(publishDecision({ changes: [{ diff: { is_breaking: false } }] }, "backward").action, "Publish Contract");
});

test("a no-op has no action and disabled compatibility checks are never described as safe", () => {
  const check = {
    summary: "Safe to auto-publish",
    changes: [{ current_version: "1.0.0", diff: { changes: [] } }],
  };
  assert.equal(publishDecision(check, "backward").action, null);
  check.changes[0].diff.changes.push({ code: "SPEC_UPDATED" });
  const verdict = publishDecision(check, "none");
  assert.equal(verdict.action, "Publish Without Checks");
  assert.equal(verdict.tone, "warning");
  assert.doesNotMatch(verdict.summary, /safe/i);
});
