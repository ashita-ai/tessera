import assert from "node:assert/strict";
import test from "node:test";
import { api } from "../src/lib/api.ts";
import { consumerReviewProblem, publicationHint } from "../src/lib/consumerReview.ts";
import { participantReviewPath, reviewPath } from "../src/lib/reviewSearch.ts";

const current = {
  changeset_id: "change", consumer_id: "billing", status: "pending", state: "required",
  previous_response_id: "none", approval_can_publish: false, impact: { service_id: "billing", blocking: true },
};

test("participant links select a consumer only for an incoming pending change", () => {
  const change = { id: "id?1", status: "pending", service_id: "orders" };
  assert.equal(participantReviewPath(change, "orders"), "/changesets/id%3F1");
  assert.equal(participantReviewPath(change, ""), "/changesets/id%3F1");
  assert.equal(participantReviewPath(change, "shop & co"), "/changesets/id%3F1?consumer_id=shop%20%26%20co");
  assert.equal(participantReviewPath({ ...change, status: "published" }, "shop"), reviewPath(change.id));
});

test("a review editor needs the exact saved response for this consumer and proposal", () => {
  const check = extra => consumerReviewProblem({ ...current, ...extra }, "change", "billing");
  assert.equal(check({}), "");
  const saved = { id: "reply", changeset_id: "change", consumer_service_id: "billing", response: "blocked" };
  const next = { state: "blocked", response: "blocked", previous_response_id: "reply", saved_response: saved };
  assert.equal(check(next), "");
  for (const extra of [
    { consumer_id: "store" }, { changeset_id: "later" }, { status: "withdrawn" }, { state: "conflict" },
    { conflict_code: "CHANGESET_STALE" }, { state: "outside_scope" }, { impact: undefined },
    { impact: { service_id: "shop" } }, { previous_response_id: undefined }, { saved_response: saved },
    { ...next, saved_response: undefined }, { ...next, response: "ready" },
    { ...next, saved_response: { ...saved, consumer_service_id: "other" } },
    { ...next, saved_response: { ...saved, changeset_id: "previous" } },
    { ...next, previous_response_id: "earlier" },
  ]) assert.ok(check(extra), JSON.stringify(extra));
});

test("approval warnings account for other teams finishing and unresolved callers", () => {
  assert.match(publicationHint(current), /finish first/);
  assert.match(publicationHint({ ...current, approval_can_publish: true }), /publish all/);
  assert.match(publicationHint({ ...current, response: "ready" }), /must confirm/);
  assert.match(publicationHint({ ...current, producer_confirmation_required: true }), /separate decision/);
  assert.match(publicationHint({ ...current, response: "ready", coverage_gap_count: 1 }), /Unresolved/);
  assert.match(publicationHint({ ...current, impact: { blocking: false } }), /advisory/);
});

test("the editor requests one consumer with no caching and a brief receipt for writes", async t => {
  const paths = [];
  t.mock.method(globalThis, "fetch", async (url, options) => {
    paths.push(url);
    if (paths.length === 1) assert.equal(options.cache, "no-store");
    return new Response("{}", { headers: { "Content-Type": "application/json" } });
  });
  await api.getConsumerReview("change?1", "billing&shipping");
  await api.acknowledgeChangeSet("change?1", { consumer_service_id: "billing&shipping", response: "blocked", expected_acknowledgment_id: "none" }, true);
  assert.deepEqual(paths, [
    "/api/v1/changesets/change%3F1/consumers/billing%26shipping?view=editor",
    "/api/v1/changesets/change%3F1/acknowledge?view=brief",
  ]);
});
