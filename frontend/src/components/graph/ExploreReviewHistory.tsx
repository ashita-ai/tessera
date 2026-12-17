import { useState } from "react";
import type { ExploreHistory, HistoryEntry } from "@/lib/api";
import { filterHistory, historyCounts, historyExample, historyFindings } from "@/lib/exploreHistory";
import { cn } from "@/lib/utils";
import { ReviewList } from "./ExploreReviewList";

interface Props {
  history?: ExploreHistory;
  error?: string;
  retry: () => void;
  select: (entry: HistoryEntry, trigger: HTMLButtonElement) => void;
}

export function ReviewHistory({ history, error, retry, select }: Props) {
  const [onlyHints, setOnlyHints] = useState(false);
  if (error) {
    return (
      <div className="rounded-lg bg-amber-dim p-3">
        <p role="alert" className="text-amber">History unavailable. {error}</p>
        <button type="button" className="py-1 font-medium text-accent hover:underline" onClick={retry}>
          Retry history
        </button>
      </div>
    );
  }
  if (!history) {
    return <p role="status">Checking up to 100 local commits… This can take several seconds.</p>;
  }
  const routes = history.route_search;
  const hinted = history.entries.filter(entry => entry.partial_hint_count);
  const filtered = onlyHints && hinted.length > 0;
  return (
    <section className="space-y-2" aria-label="Recent changes">
      <div role="status">
        <h3 className="text-sm font-semibold text-t1">{historyCounts(history)}</h3>
        <p>From <code title={history.head_commit}>{history.head_commit.slice(0, 12)}</code> · Contracts and Go JSON compared with each first parent.</p>
        {routes && (
          <p className={routes.limited ? "text-amber" : undefined}>
            {routes.candidate_pairs
              ? `HTTP routes checked in ${routes.checked_pairs} of ${routes.candidate_pairs} candidate commit${routes.candidate_pairs === 1 ? "" : "s"}.`
              : routes.limited ? "HTTP source search unavailable." : "No likely HTTP changes found in edited files."}
            {routes.limited ? " Coverage is limited." : " Only selected source changes are checked."}
          </p>
        )}
        {history.entries.some(entry => entry.missing_registrations || entry.removed_response_keys || entry.response_keys_made_optional || entry.response_maps_unresolved) && (
          <p>Missing registrations, removed or newly optional response keys and lost response evidence block a freeze.</p>
        )}
        {history.entries.some(entry => entry.new_response_reads) && (
          <p>New client reads suggest a rollout test. They do not block a freeze on their own.</p>
        )}
        {history.truncated && <p className="text-amber">Scan limit reached. Older commits may be missing.</p>}
        {history.incomplete_count > 0 && <p className="text-amber">Incomplete checks may miss changes.</p>}
        {hinted.length > 0 && <p>Provisional hints cover operations outside the paths Tessera had to exclude. Repair the contract and compare again to verify them.</p>}
      </div>
      {hinted.length > 0 && hinted.length < history.entries.length && (
        <label className="flex cursor-pointer items-center gap-2 py-1 font-medium text-t1">
          <input type="checkbox" checked={filtered} onChange={event => setOnlyHints(event.target.checked)} />
          Only commits with provisional hints ({hinted.length} of {history.entries.length})
        </label>
      )}
      {!history.entries.length ? (
        <p>{history.compared_count ? "No findings in the checks completed." : "No commits were compared."}</p>
      ) : (
        <ReviewList key={filtered ? "hints" : "all"} rows={filtered ? hinted : history.entries} label="commits" placeholder="Search commits or findings" filter={filterHistory}>
          {(rows) => (
            <ol className="divide-y divide-line rounded-lg border border-line bg-bg">
              {rows.map((entry) => (
                <li key={entry.head_commit} className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 px-3 py-2">
                  <div className="min-w-0 flex-auto sm:flex-1">
                    <p id={`finding-${entry.head_commit}`} className="font-medium text-t1">{entry.summary || "Incomplete comparison"}</p>
                    {entry.example && (
                      <p className="text-t2" title={entry.example.rule}>Example · {historyExample(entry)}</p>
                    )}
                    <p className={cn("text-[11px]", entry.breaking_count || entry.invalid_count ? "text-red"
                      : entry.warning_count || entry.missing_registrations || entry.removed_response_keys || entry.response_keys_made_optional || entry.response_maps_unresolved || entry.new_response_reads || entry.wire_count || entry.wire_issue_count || entry.error ? "text-amber" : "text-t2")}>
                      {historyFindings(entry)}
                    </p>
                    {entry.error && <p className="text-amber">{entry.error}</p>}
                  </div>
                  <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                    <time dateTime={entry.committed_at} title={entry.committed_at} className="text-[11px]">{entry.committed_at.slice(0, 10)}</time>
                    <button type="button" className="rounded border border-line-strong bg-bg-raised px-2 py-1.5 font-medium text-accent hover:border-accent"
                      aria-describedby={`finding-${entry.head_commit}`} title={entry.head_commit}
                      onClick={(event) => select(entry, event.currentTarget)}>
                      Review <code>{entry.head_commit.slice(0, 12)}</code>
                    </button>
                  </div>
                </li>
              ))}
            </ol>
          )}
        </ReviewList>
      )}
    </section>
  );
}
