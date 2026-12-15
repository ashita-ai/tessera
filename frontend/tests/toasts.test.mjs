import test from "node:test";
import assert from "node:assert/strict";
import { enqueueToast } from "../src/lib/toasts.ts";

const copied = { id: 1, title: "Copied", tone: "success", description: "Review" };
const error = { id: 2, title: "Failed", tone: "error", description: "Offline" };

test("repeated feedback replaces the matching entry and renews its timer", () => {
  const items = [copied, error];
  const newer = { ...copied, id: 3 };
  assert.deepEqual(enqueueToast(items, newer), [error, newer]);
  assert.deepEqual(items, [copied, error]);
  assert.equal(enqueueToast(items, { ...newer, tone: "info" }).length, 3);
  assert.equal(enqueueToast(items, { ...newer, description: "Trace" }).length, 3);
});

test("routine feedback cannot displace errors and the queue stays bounded", () => {
  const errors = ["A", "B", "C", "D"].map((title, id) => ({ ...error, title, id }));
  assert.deepEqual(enqueueToast(errors, copied), errors);
  const latest = { ...error, id: 8 };
  assert.deepEqual(enqueueToast(errors, latest), [...errors.slice(1), latest]);
  assert.deepEqual(enqueueToast([errors[0], copied, errors[1], errors[2]], latest), [...errors.slice(0, 3), latest]);
});
