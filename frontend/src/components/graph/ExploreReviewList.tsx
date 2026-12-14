import { Fragment, useMemo, useRef, useState, type ReactNode } from "react";

export const pageSize = 6;

// Keep large diffs and caller lists out of the DOM until requested.
export function ReviewPage<T>({ rows, label, children }: { rows: T[]; label: string; children: (visible: T[]) => ReactNode }) {
  const [page, setPage] = useState(0);
  const start = page * pageSize;
  const end = Math.min(start + pageSize, rows.length);
  return (
    <>
      {rows.length > pageSize && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span role="status">{start + 1}–{end} of {rows.length} {label}</span>
          <div className="flex gap-3">
            <button type="button" className="py-1 text-accent aria-disabled:text-t3" aria-disabled={!page}
              aria-label={`Previous ${label}`} onClick={() => page && setPage(page - 1)}>Previous</button>
            <button type="button" className="py-1 text-accent aria-disabled:text-t3" aria-disabled={end === rows.length}
              aria-label={`Next ${label}`} onClick={() => end < rows.length && setPage(page + 1)}>Next</button>
          </div>
        </div>
      )}
      <Fragment key={page}>{children(rows.slice(start, end))}</Fragment>
    </>
  );
}

interface ReviewListProps<T> {
  rows: T[];
  label: string;
  placeholder: string;
  filter: (rows: T[], query: string) => T[];
  showSearch?: boolean;
  children: (visible: T[]) => ReactNode;
}

export function ReviewList<T>({ rows, label, filter, placeholder, showSearch, children }: ReviewListProps<T>) {
  const [query, setQuery] = useState("");
  const search = useRef<HTMLInputElement>(null);
  const filtered = useMemo(() => filter(rows, query), [filter, rows, query]);
  return (
    <>
      {(rows.length > pageSize || showSearch) && (
        <input ref={search} type="search" aria-label={placeholder} placeholder={placeholder}
          value={query} onChange={(event) => setQuery(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === "Escape" && query) {
              event.preventDefault();
              setQuery("");
            }
          }}
          className="block w-full rounded-md border border-line-strong bg-bg px-3 py-2 text-t1" />
      )}
      {filtered.length ? (
        <ReviewPage key={query} rows={filtered} label={label}>{children}</ReviewPage>
      ) : (
        <p role="status">No matching {label}.{" "}
          <button type="button" className="text-accent hover:underline"
            onClick={() => { setQuery(""); search.current?.focus(); }}>Clear search</button>
        </p>
      )}
    </>
  );
}
