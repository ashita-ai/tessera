import type { ChangeSetDetailResponse } from "./api";

// These are adjacent reviews in a chain. The replacement may itself have
// been withdrawn or published, so its status comes from its own detail GET.
export function reviewLinks(detail: ChangeSetDetailResponse) {
  const { id, status } = detail.changeset;
  const path = (target?: string) => {
    if (!target?.trim() || target === id || target === "." || target === "..") return;
    return `/changesets/${encodeURIComponent(target)}`;
  };
  const replacement = path(detail.replacement_changeset_id);
  return {
    previous: path(detail.replaces_changeset_id),
    replacement,
    isPending: status === "pending" && !replacement,
  };
}
