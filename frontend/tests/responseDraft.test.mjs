import assert from "node:assert/strict";
import test from "node:test";
import { api, ApiError } from "../src/lib/api.ts";
import { afterResponse, responseDraft, responseInput, responseState, unchangedResponse } from "../src/lib/responseDraft.ts";

const saved = {
  id: "rev-a", response: "migrating", notes: "Previous reviewer’s plan",
  migration_deadline: "2027-03-04T12:34:00Z",
};

test("the first response requires an absent acknowledgment and later actions pin the exact saved ID", () => {
  const initial = responseDraft();
  assert.equal(responseState(initial), "current");
  assert.deepEqual(responseInput("app", initial, "approved"), {
    consumer_service_id: "app", response: "approved", expected_acknowledgment_id: "none",
    notes: undefined, migration_deadline: undefined,
  });
  assert.equal(responseState(initial, saved), "changed");
  const current = responseDraft(saved);
  assert.equal(responseState(current, saved), "current");
  assert.equal(responseState(current, { ...saved, id: "rev-b" }), "changed");
  assert.equal(responseInput("app", current, "blocked").expected_acknowledgment_id, saved.id);
  assert.equal(current.notes, "");
  assert.equal(current.deadline, "");
});

test("copying a plan is explicit and only Migrating sends a deadline", () => {
  const copy = responseDraft(saved, true);
  const input = responseInput("app", copy, "migrating");
  assert.equal(input.notes, saved.notes);
  assert.equal(Date.parse(input.migration_deadline), Date.parse(saved.migration_deadline));
  for (const response of ["approved", "blocked"]) {
    assert.equal(responseInput("app", copy, response).migration_deadline, undefined);
    assert.equal(afterResponse(copy, copy, response, "rev-b").deadline, copy.deadline);
  }
});

test("a successful write clears only the submitted draft and detects a concurrent overwrite even with identical content", () => {
  const submitted = responseDraft(saved, true);
  const cleared = afterResponse(submitted, submitted, "migrating", "rev-b");
  assert.equal(cleared.notes, "");
  assert.equal(cleared.deadline, "");
  assert.equal(responseState(cleared, saved), "waiting");
  assert.equal(responseState(cleared, { ...saved, id: "rev-b" }), "current");
  assert.equal(responseState(cleared, { ...saved, id: "rev-c" }), "changed");
  const edited = { ...submitted, notes: "New plan", deadline: "2030-08-20T12:00" };
  const kept = afterResponse(edited, submitted, "migrating", "rev-b");
  assert.equal(kept.notes, edited.notes);
  assert.equal(kept.deadline, edited.deadline);
  assert.equal(responseInput("app", kept, "approved").expected_acknowledgment_id, "rev-b");
});

test("a rejected write stays blocked across failed or stale refreshes, with or without a draft", () => {
  for (const submitted of [responseDraft(), responseDraft(saved, true)]) {
    const rejected = afterResponse(submitted, submitted, "approved");
    assert.equal(rejected.notes, submitted.notes);
    assert.equal(rejected.deadline, submitted.deadline);
    assert.equal(responseState(rejected, submitted.revision === "none" ? undefined : saved), "waiting");
    const newer = { ...saved, id: "rev-new", response: "blocked" };
    assert.equal(responseState(rejected, newer), "changed");
    assert.equal(responseState(responseDraft(newer), newer), "current");
  }
});

test("POST sends the observed ID and surfaces a stale acknowledgment without replaying it", async (t) => {
  const fetch = t.mock.method(globalThis, "fetch", async (path, options) => {
    assert.equal(path, "/api/v1/changesets/review/acknowledge");
    assert.equal(options.method, "POST");
    assert.deepEqual(JSON.parse(options.body), {
      actor: "web-ui", consumer_service_id: "app", response: "approved", expected_acknowledgment_id: "rev-a",
    });
    return Response.json({ code: "ACKNOWLEDGMENT_STALE", error: "Review the latest response." }, { status: 409 });
  });
  const input = responseInput("app", responseDraft(saved), "approved");
  await assert.rejects(api.acknowledgeChangeSet("review", input), (err) =>
    err instanceof ApiError && err.status === 409 && err.code === "ACKNOWLEDGMENT_STALE");
  assert.equal(fetch.mock.callCount(), 1);
});

test("repeating a response cannot silently drop a plan, deadline, or approval note", () => {
  const plan = { ...saved, migration_deadline: "2027-03-04T12:34:56.111Z" };
  const blank = responseDraft(plan);
  assert.equal(unchangedResponse(blank, "migrating", plan), true);
  assert.equal(unchangedResponse({ ...blank, notes: " " }, "migrating", plan), true);
  const notes = { ...blank, notes: "Testing" };
  assert.equal(unchangedResponse(notes, "migrating", plan), false);
  assert.equal(responseInput("app", notes, "migrating", plan).migration_deadline, plan.migration_deadline);
  const date = { ...blank, deadline: "2030-04-01T12:00" };
  assert.equal(responseInput("app", date, "migrating", plan).notes, saved.notes);
  assert.equal(responseInput("app", date, "approved", plan).notes, undefined);
  assert.equal(responseInput("app", date, "approved", plan).migration_deadline, undefined);
  assert.equal(unchangedResponse(date, "blocked", { ...plan, response: "blocked" }), true);
  const approved = { ...plan, response: "approved" };
  assert.equal(unchangedResponse(blank, "approved", approved), false);
  assert.equal(responseInput("app", blank, "approved", approved).notes, approved.notes);
  assert.equal(responseInput("app", blank, "approved", { ...approved, id: "newer" }).notes, undefined);
});

test("a copied plan retains deadline precision and can be deliberately cleared", () => {
  const plan = { ...saved, migration_deadline: "2027-03-04T12:34:56.123Z" };
  const copy = responseDraft(plan, true);
  assert.equal(responseInput("app", copy, "migrating", plan).migration_deadline, plan.migration_deadline);
  const cleared = { ...copy, notes: "", deadline: "" };
  assert.equal(unchangedResponse(cleared, "migrating", plan), false);
  const input = responseInput("app", cleared, "migrating", plan);
  assert.equal(input.notes, undefined);
  assert.equal(input.migration_deadline, undefined);
  assert.equal(afterResponse(cleared, cleared, "migrating", "rev-b").copied, undefined);
});

test("ready keeps the previous response ID and only the producer confirms with a review token", async (t) => {
  const input = responseInput("app", responseDraft(saved), "ready");
  assert.equal(input.expected_acknowledgment_id, "rev-a");
  assert.equal(input.response, "ready");
  assert.equal(input.migration_deadline, undefined);
  const token = "9".repeat(64);
  const fetch = t.mock.method(globalThis, "fetch", async (path, options) => {
    assert.equal(path, "/api/v1/changesets/rev%2F1/finalize");
    assert.equal(options.method, "POST");
    assert.deepEqual(JSON.parse(options.body), { actor: "web-ui", finalization_token: token });
    return Response.json({ code: "FINALIZATION_STALE", error: "Review changed" }, { status: 409 });
  });
  await assert.rejects(api.finalizeChangeSet("rev/1", token), (err) =>
    err instanceof ApiError && err.code === "FINALIZATION_STALE");
  assert.equal(fetch.mock.callCount(), 1);
});
