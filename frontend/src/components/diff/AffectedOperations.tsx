import { useMemo, useState } from "react";
import type { DiffChange } from "@/lib/api";
import { diffScope, scopePage } from "@/lib/diffScope";

export function AffectedOperations({ change }: { change: DiffChange }) {
  const [open, setOpen] = useState(false);
  const scope = useMemo(() => diffScope(change), [change]);
  return (
    <details
      className="mt-2 min-w-0 rounded-md border border-line bg-bg-raised text-xs [overflow-wrap:anywhere]"
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <summary className="cursor-pointer rounded-md px-3 py-2 font-medium text-accent">
        {scope.operations} affected {scope.operations === 1 ? "operation" : "operations"}
        {scope.locations > 0 && (
          <span className="text-t2"> · {scope.locations} {scope.locations === 1 ? "location" : "locations"}</span>
        )}
      </summary>
      {open && <ScopeList scope={scope} />}
    </details>
  );
}

function ScopeList({ scope }: { scope: ReturnType<typeof diffScope> }) {
  const [query, setQuery] = useState("");
  const [page, setPage] = useState(0);
  const { rows, total, start, current, last } = scopePage(scope.rows, query, page);
  const label = scope.locations ? "Search operations and response paths" : "Search affected operations";
  return (
    <div className="space-y-2 px-3 pb-2">
      <input
        type="search"
        aria-label={label}
        placeholder={label}
        value={query}
        onChange={(event) => { setQuery(event.target.value); setPage(0); }}
        className="block w-full min-w-0 rounded-md border border-line-strong bg-bg px-2 py-1.5 text-t1 placeholder:text-t3"
      />
      {total > 0 && (
        <ul key={current + query} className="max-h-56 divide-y divide-line overflow-y-auto pr-1 font-mono text-[11px]">
          {rows.map(({ operation, path }, i) => (
            <li key={i} className="py-1.5">
              {path?.startsWith(operation + ".") ? (
                <code className="text-t2"><span className="text-t1">{operation}</span>{path.slice(operation.length)}</code>
              ) : (
                <>
                  <code className="text-t1">{operation}</code>
                  {path && path !== operation && <code className="block text-t2">{path}</code>}
                </>
              )}
            </li>
          ))}
        </ul>
      )}
      {(query || last > 0) && (
        <div className="flex flex-wrap items-center justify-between gap-2 text-[11px]">
          <span role="status" className="text-t2">
            {!total ? "No matches" : `${start + 1}–${start + rows.length} of ${total}`}
          </span>
          {last > 0 && (
            <div className="flex gap-3">
              <button type="button" className="py-1 text-accent disabled:text-t3" disabled={current === 0}
                onClick={() => setPage(current - 1)}>Previous</button>
              <button type="button" className="py-1 text-accent disabled:text-t3" disabled={current === last}
                onClick={() => setPage(current + 1)}>Next</button>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
