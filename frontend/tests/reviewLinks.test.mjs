import assert from "node:assert/strict";
import test from "node:test";
import { reviewLinks } from "../src/lib/reviewLinks.ts";

const changeset = { id: "middle", status: "pending" };

test("optional review links can arrive with the detail GET after a replacement POST", () => {
  const post = { changeset };
  assert.deepEqual(reviewLinks(post), { previous: undefined, replacement: undefined, isPending: true });
  const detail = { ...post, replaces_changeset_id: "first" };
  assert.deepEqual(reviewLinks(detail), { previous: "/changesets/first", replacement: undefined, isPending: true });
});

test("intermediate reviews point in both directions and cannot accept new responses", () => {
  const detail = {
    changeset: { ...changeset, status: "withdrawn" },
    replaces_changeset_id: "first", replacement_changeset_id: "third",
  };
  assert.deepEqual(reviewLinks(detail), {
    previous: "/changesets/first", replacement: "/changesets/third", isPending: false,
  });
  assert.equal(reviewLinks({ ...detail, changeset }).isPending, false);
});

test("closed reviews without a replacement stay historical without inventing a link", () => {
  for (const status of ["withdrawn", "published", "rejected", "expired", "approved"]) {
    assert.deepEqual(reviewLinks({ changeset: { ...changeset, status } }), {
      previous: undefined, replacement: undefined, isPending: false,
    });
  }
});

test("links stay local and skip empty, self-referencing or dot segments", () => {
  for (const target of ["", " ", "middle", ".", ".."]) {
    const links = reviewLinks({ changeset, replacement_changeset_id: target, replaces_changeset_id: target });
    assert.equal(links.previous, undefined);
    assert.equal(links.replacement, undefined);
  }
  const links = reviewLinks({ changeset, replaces_changeset_id: "team/service?review#1" });
  assert.equal(links.previous, "/changesets/team%2Fservice%3Freview%231");
});
