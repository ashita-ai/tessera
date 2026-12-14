import assert from "node:assert/strict";
import test from "node:test";
import { api, ApiError } from "../src/lib/api.ts";
import {
  checkedRebaseInput, chooseValue, rebaseConsumers, resolutionProgress, selectedValue,
} from "../src/lib/rebase.ts";

const path = "/paths/~1orders~1{id}/get/responses/200/content/application~1json/schema/~0field";
const overlaps = [
  { path, base: null, active: "null", proposed: "type: string" },
  { path: "/required", base: "[id]", active: "[id, name]", proposed: null },
];
const first = { interface_name: "public", active_contract_id: "one", overlaps };
const second = { interface_name: "private", active_contract_id: "two", overlaps: [overlaps[0]] };
const baseline = "active-v1";
const draft = { id: "old", baseline, choices: {} };
const review = { id: "old", service_id: "producer", status: "pending" };
const preview = {
  status: "ready",
  rebase_token: "rebase-token",
  check: {
    service_id: "producer", requires_proposal: true, check_token: "ordinary-check-token",
    changes: [{ interface_name: "public", raw_spec: "openapi: 3.1.0", proposed_version: "2.0.0", diff: {} }],
  },
};

test("overlaps require explicit choices per interface and preserve escaped JSON pointers", () => {
  const issues = [first, second];
  assert.deepEqual(resolutionProgress(issues, draft.choices), { total: 3, resolved: 0, manual: false, complete: false });
  const a = chooseValue(draft, first, path, "active");
  const b = chooseValue(a, second, path, "proposed");
  assert.equal(resolutionProgress(issues, b.choices).complete, false);
  const c = chooseValue(b, first, "/required", "proposed");
  assert.deepEqual(resolutionProgress(issues, c.choices), { total: 3, resolved: 3, manual: false, complete: true });
  assert.deepEqual(c.choices, {
    public: { active_contract_id: "one", paths: { [path]: "active", "/required": "proposed" } },
    private: { active_contract_id: "two", paths: { [path]: "proposed" } },
  });
  assert.deepEqual(draft.choices, {});
  assert.equal(selectedValue(a.choices, first, "/required"), undefined);
  assert.equal(selectedValue(a.choices, second, path), undefined);
  assert.equal(chooseValue(c, first, "/not-an-overlap", "active"), c);
});

test("a different active contract drops previous choices and a manual conflict prevents replacement", () => {
  const chosen = chooseValue(draft, second, path, "active");
  const updated = { ...second, active_contract_id: "new-version", overlaps };
  assert.equal(selectedValue(chosen.choices, updated, path), undefined);
  const changed = chooseValue(chosen, updated, "/required", "proposed");
  assert.deepEqual(changed.choices.private, { active_contract_id: "new-version", paths: { "/required": "proposed" } });
  const manual = { interface_name: "rpc", message: "Merge manually." };
  assert.deepEqual(resolutionProgress([second, manual], chosen.choices), { total: 1, resolved: 1, manual: true, complete: false });
  assert.equal(resolutionProgress([{ ...second, active_contract_id: undefined }], chosen.choices).manual, true);
  assert.equal(resolutionProgress([], {}).complete, false);
  assert.equal(chooseValue(chosen, manual, path, "active"), chosen);
});

test("interface names that shadow object keys remain ordinary data", () => {
  const conflict = { ...first, interface_name: "__proto__" };
  const selected = chooseValue(draft, conflict, path, "active");
  assert.equal(Object.getPrototypeOf(selected.choices), Object.prototype);
  assert.equal(selectedValue(selected.choices, conflict, path), "active");
  assert.equal(JSON.parse(JSON.stringify(selected.choices))["__proto__"].active_contract_id, "one");
});

test("replacement requires the latest complete preview for this exact pending review", () => {
  const chosen = chooseValue(draft, second, path, "active");
  const edited = chooseValue(chosen, second, path, "proposed");
  assert.deepEqual(checkedRebaseInput(review, baseline, chosen, chosen, preview), {
    choices: chosen.choices, rebase_token: "rebase-token",
  });
  assert.equal(checkedRebaseInput(review, "active-v2", chosen, chosen, preview), undefined);
  assert.equal(checkedRebaseInput(review, baseline, edited, chosen, preview), undefined);
  assert.equal(checkedRebaseInput(review, baseline, chosen, undefined, preview), undefined);
  assert.equal(checkedRebaseInput({ ...review, id: "other" }, baseline, chosen, chosen, preview), undefined);
  assert.equal(checkedRebaseInput({ ...review, status: "withdrawn" }, baseline, chosen, chosen, preview), undefined);
  for (const patch of [
    { status: "conflict" }, { status: "resubmit" }, { status: "already_applied" },
    { conflicts: [first] }, { rebase_token: "  " }, { check: undefined },
    { check: { ...preview.check, service_id: "other" } },
    { check: { ...preview.check, requires_proposal: false } },
    { check: { ...preview.check, changes: [] } },
    { check: { ...preview.check, changes: [{ ...preview.check.changes[0], raw_spec: undefined }] } },
  ]) {
    assert.equal(checkedRebaseInput(review, baseline, draft, draft, { ...preview, ...patch }), undefined);
  }
});

test("recalculated consumers use service identity and always show replacement evidence", () => {
  const old = { service_id: "1", service_name: "web", owner_team_name: "old" };
  const updated = { ...old, owner_team_name: "new", reason: "Uses GET /orders" };
  const removed = { service_id: "2", service_name: "client" };
  const added = { service_id: "3", service_name: "client" };
  assert.deepEqual(rebaseConsumers([old, removed], [updated, added]), {
    added: [added], retained: [updated], removed: [removed],
  });
});

test("rebase requests send only pinned choices and the rebase token and preserve stale responses", async (t) => {
  const calls = [];
  const responses = [
    Response.json({ status: "conflict", conflicts: [first] }),
    Response.json(preview),
    Response.json({ changeset: { id: "new" } }, { status: 201 }),
    Response.json({ code: "REBASE_STALE", error: "Preview again." }, { status: 409 }),
  ];
  t.mock.method(globalThis, "fetch", async (url, options) => {
    calls.push([options.method, url, JSON.parse(options.body)]);
    return responses.shift();
  });
  const id = "review/test";
  const initial = await api.previewRebase(id);
  assert.equal(initial.conflicts[0].overlaps[0].base, null);
  assert.equal(initial.conflicts[0].overlaps[0].active, "null");
  const choices = chooseValue(chooseValue(draft, first, path, "active"), first, "/required", "proposed").choices;
  assert.deepEqual(await api.previewRebase(id, choices), preview);
  const body = { choices, rebase_token: preview.rebase_token };
  assert.equal((await api.rebaseChangeSet(id, { ...body, ...preview.check, actor: "ignored" })).changeset.id, "new");
  const endpoint = "/api/v1/changesets/review%2Ftest/rebase";
  assert.deepEqual(calls, [
    ["POST", endpoint + "/preview", {}],
    ["POST", endpoint + "/preview", { choices }],
    ["POST", endpoint, { actor: "web-ui", ...body }],
  ]);
  await assert.rejects(api.rebaseChangeSet(id, body), (err) =>
    err instanceof ApiError && err.status === 409 && err.code === "REBASE_STALE");
});
