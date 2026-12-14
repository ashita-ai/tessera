import { useMemo, useState } from "react";
import type { DiffChange } from "@/lib/api";
import { reviewChanges } from "@/lib/exploreReview";
import { DiffChangeList } from "./DiffViewer";

// Keep new checks as easy to skim as a local Git review. Existing ChangeSets
// retain the original order for the historical record.
export function CheckedChanges({ changes }: { changes: DiffChange[] }) {
  const [page, setPage] = useState(0);
  const ordered = useMemo(() => reviewChanges(changes), [changes]);
  const size = 5;
  const start = page * size;
  const end = Math.min(start + size, ordered.length);
  return (
    <>
      {ordered.length > size && (
        <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 text-xs text-t2">
          <span role="status">{start + 1}–{end} of {ordered.length} changes</span>
          <div className="flex gap-3">
            <button type="button" aria-disabled={!page} aria-label="Previous changes"
              className="py-1 text-accent aria-disabled:text-t3" onClick={() => page > 0 && setPage(page - 1)}>
              Previous
            </button>
            <button type="button" aria-disabled={end === ordered.length} aria-label="Next changes"
              className="py-1 text-accent aria-disabled:text-t3" onClick={() => end < ordered.length && setPage(page + 1)}>
              Next
            </button>
          </div>
        </div>
      )}
      <DiffChangeList key={start} changes={ordered.slice(start, end)} />
    </>
  );
}
