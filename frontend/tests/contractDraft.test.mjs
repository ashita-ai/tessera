import assert from "node:assert/strict";
import test from "node:test";
import {
  contractDraft, toSubmission, checkRequest, checkedPublishInput, publishDecision,
  contractFileTypes, uploadProtocol, editedInterfaces,
} from "../src/lib/contractDraft.ts";

const serviceInterface = {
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
  const interfaces = [saved];
  const drafts = { orders: contractDraft(saved), "": contractDraft() };
  assert.deepEqual(editedInterfaces(drafts, structuredClone(interfaces)), []);
  drafts.orders.latency = "";
  drafts[""].spec = "type Query { order: String }";
  assert.deepEqual(editedInterfaces(drafts, interfaces), ["orders", ""]);
  drafts.orders.latency = "120";
  assert.deepEqual(editedInterfaces(drafts, interfaces), [""]);
  drafts.orders.spec += "message Changed {}";
  assert.deepEqual(editedInterfaces(drafts, interfaces), ["orders", ""]);
});

test("a slow check cannot authorize a changed draft or another interface", () => {
  const draft = { interfaces: [toSubmission(contractDraft(serviceInterface))] };
  const check = checkRequest(draft);
  const result = { check_token: "token-1" };
  assert.equal(check.input.interfaces[0].expected_contract_id, "v1-id");
  assert.equal(checkedPublishInput({ ...draft, title: "updated" }, check, result), undefined);
  assert.equal(checkedPublishInput({ interfaces: [] }, check, result), undefined);
  assert.equal(checkedPublishInput(draft, check, undefined), undefined);
  assert.equal(checkedPublishInput(draft, check, { check_token: "" }), undefined);
  assert.equal(checkedPublishInput(draft, check, {}), undefined);
  assert.deepEqual(checkedPublishInput(draft, check, result), { ...check.input, check_token: "token-1" });
});

test("rechecking the latest baseline preserves the draft and binds only the new token", () => {
  const draft = { source_ref: "preview", interfaces: [toSubmission(contractDraft(serviceInterface))] };
  const check = checkRequest(draft, true);
  const request = JSON.parse(JSON.stringify(check.input));
  assert.equal(draft.interfaces[0].expected_contract_id, "v1-id");
  assert(!Object.hasOwn(request.interfaces[0], "expected_contract_id"));
  const publish = checkedPublishInput(draft, check, { check_token: "fresh" });
  assert.deepEqual(JSON.parse(JSON.stringify(publish)), { ...request, check_token: "fresh" });
  assert.equal(publish.interfaces[0].raw_spec, draft.interfaces[0].raw_spec);
});

test("the publish action distinguishes immediate breaking releases from consumer reviews", () => {
  const result = { changes: [{ diff: { is_breaking: true } }] };
  assert.equal(publishDecision({ ...result, requires_proposal: true }, "backward").action, "Open Breaking ChangeSet");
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
