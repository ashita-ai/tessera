import type { ExploreHistory, HistoryEntry } from "@/lib/api";
import { filterHistory, historyCounts, historyFindings } from "@/lib/exploreHistory";
import { cn } from "@/lib/utils";
import { ReviewList } from "./ExploreReviewList";

interface Props {
  history?: ExploreHistory;
  error?: string;
  retry: () => void;
  select: (entry: HistoryEntry, trigger: HTMLButtonElement) => void;
}

export function ReviewHistory({ history, error, retry, select }: Props) {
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
  return (
    <section className="space-y-2" aria-label="Recent changes">
      <div role="status">
        <h3 className="text-sm font-semibold text-t1">{historyCounts(history)}</h3>
        <p>Starting at <code title={history.head_commit}>{history.head_commit.slice(0, 12)}</code>, each commit is
          compared with its first parent. Only contract edits, Go JSON findings and incomplete checks appear here.</p>
        {history.truncated && <p className="text-amber">The scan reached its time or commit limit. Older commits may be missing.</p>}
        {history.incomplete_count > 0 && <p className="text-amber">Incomplete checks may miss changes.</p>}
      </div>
      {!history.entries.length ? (
        <p>{history.compared_count ? "No contract edits or Go JSON findings in the commits checked." : "No commits were compared."}</p>
      ) : (
        <ReviewList rows={history.entries} label="commits" placeholder="Search commits or findings" filter={filterHistory}>
          {(rows) => (
            <ol className="divide-y divide-line rounded-lg border border-line bg-bg">
              {rows.map((entry) => (
                <li key={entry.head_commit} className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 px-3 py-2">
                  <div className="min-w-0 flex-auto sm:flex-1">
                    <p id={`finding-${entry.head_commit}`} className="font-medium text-t1">{entry.summary || "Incomplete comparison"}</p>
                    <p className={cn("text-[11px]", entry.breaking_count || entry.invalid_count ? "text-red"
                      : entry.wire_count || entry.wire_issue_count || entry.error ? "text-amber" : "text-t2")}>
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
