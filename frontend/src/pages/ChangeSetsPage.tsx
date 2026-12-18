import { Link, useSearchParams } from "react-router-dom";
import { useSearchTerm } from "@/lib/useSearchTerm";
import { participantLabel, participantReviewPath, reviewFilter, reviewFilters } from "@/lib/reviewSearch";
import { useChangeSets } from "@/lib/useChangeSets";
import { ProtocolBadge, StatusBadge } from "@/components/shared/Badges";
import { EmptyState, LoadError, Skeleton } from "@/components/shared/EmptyState";
import { ArrowRightIcon, SearchIcon } from "@/components/shared/Icons";
import { cn, formatCompact, formatDate } from "@/lib/utils";

export function ChangeSetsPage() {
  const [params, setParams] = useSearchParams();
  const status = reviewFilter(params.get("status"));
  const search = params.get("q") ?? "";
  const participant = params.get("participant_id") ?? "";
  const term = useSearchTerm(search);
  const {
    changesets, isLoading, error, refetch, hasNextPage, fetchNextPage, isFetchingNextPage, isFetchNextPageError,
  } = useChangeSets(status, term, participant);
  const searching = isLoading || search.trim() !== term;
  const update = (key: string, value: string) => {
    const next = new URLSearchParams(params);
    if (value) next.set(key, value);
    else next.delete(key);
    setParams(next, { replace: true });
  };

  return (
    <div className="space-y-5 animate-enter [overflow-wrap:anywhere]">
      <div>
        <h1 className="text-lg font-semibold text-t1">ChangeSets</h1>
        <p className="text-xs text-t3">
          Review proposed changes with the services that depend on them. The last approval publishes once caller coverage is confirmed.
        </p>
      </div>
      {participant && (
        <div className="flex flex-wrap items-center gap-2 text-xs text-t2">
          <span>Producer or affected consumer · <strong>{participantLabel(changesets, participant)}</strong></span>
          <button type="button" onClick={() => update("participant_id", "")} className="text-accent hover:underline">
            Show all services
          </button>
        </div>
      )}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div role="group" aria-label="Filter by status" className="flex flex-wrap items-center rounded-lg border border-line bg-bg-raised p-1">
          {reviewFilters.map((tab) => (
            <button
              key={tab}
              type="button"
              aria-pressed={status === tab}
              onClick={() => update("status", tab === "all" ? "" : tab)}
              className={cn(
                "rounded-md px-2.5 py-2 text-xs font-medium capitalize transition-colors sm:px-4",
                status === tab ? "bg-accent-dim text-accent" : "text-t2 hover:text-t1",
              )}
            >
              {tab}
            </button>
          ))}
        </div>
        <div className="relative w-full max-w-sm">
          <SearchIcon className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-t3" />
          <input
            type="search"
            value={search}
            onChange={(event) => update("q", event.target.value)}
            aria-label="Search reviews by title, service, team, operation or field"
            placeholder="Search titles, services, teams, operations or fields"
            className="w-full rounded-md border border-line bg-bg-raised py-2 pl-8 pr-2 text-xs text-t1 placeholder:text-t3"
          />
        </div>
      </div>
      {!searching && (!error || isFetchNextPageError) && (
        <p role="status" className="text-xs text-t3">
          {hasNextPage && "Showing the latest "}{changesets.length} {changesets.length === 1 ? "review" : "reviews"}
        </p>
      )}

      {searching ? (
        <div className="space-y-3">
          {Array.from({ length: 3 }).map((_, i) => (
            <Skeleton key={i} className="h-28 w-full rounded-xl" />
          ))}
        </div>
      ) : error && !isFetchNextPageError ? (
        <LoadError resource="ChangeSets" error={error} retry={refetch} />
      ) : changesets.length === 0 ? (
        search.trim() || participant || status !== "all" ? (
          <EmptyState
            title={search.trim() || participant ? "No matching reviews" : `No ${status} ChangeSets`}
            description="Try another search or status."
            action={<button type="button" className="text-xs text-accent" onClick={() => setParams({}, { replace: true })}>Clear filters</button>}
          />
        ) : (
          <EmptyState
            title="No ChangeSets yet"
            description="Publish a contract and register its callers. Breaking changes that need consumer approval will appear here."
            action={<Link to="/diff" className="text-xs text-accent">Try a sample breaking change &rarr;</Link>}
          />
        )
      ) : (
        <div className="space-y-3">
          {changesets.map((cs) => {
            const breakingCount = (cs.changes ?? []).reduce(
              (sum, ch) => sum + (ch.diff?.breaking_count ?? 0),
              0,
            );
            const consumers = (cs.affected_services ?? []).map((svc) => svc.service_name);
            const totalCallsAtRisk = (cs.affected_services ?? []).reduce(
              (sum, a) => sum + (a.observed_calls || 0),
              0,
            );

            return (
              <Link
                key={cs.id}
                to={participantReviewPath(cs, participant)}
                className="group block rounded-xl border border-line bg-bg-raised p-4 transition-colors hover:border-line-strong"
              >
                <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <StatusBadge status={cs.status} />
                      <span className="font-mono text-xs text-accent">{cs.service_name}</span>
                      {cs.source_ref && (
                        <span className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t3">
                          {cs.source_ref}
                        </span>
                      )}
                      {cs.force_published && (
                        <span className="rounded border border-red/30 bg-red-dim px-1.5 py-0.5 font-mono text-[10px] text-red">
                          FORCE PUBLISHED
                        </span>
                      )}
                    </div>
                    <h2 className="mt-2 text-sm font-semibold text-t1 group-hover:text-accent">
                      {cs.title}
                    </h2>
                    {cs.description && (
                      <p className="mt-1 line-clamp-2 text-xs text-t2">{cs.description}</p>
                    )}
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5 sm:max-w-[40%] sm:flex-col sm:items-end">
                    <div className="flex items-center gap-1.5">
                      {breakingCount > 0 && (
                        <span className="rounded border border-red/30 bg-red-dim px-2 py-0.5 font-mono text-[10.5px] font-medium text-red">
                          {breakingCount} breaking
                        </span>
                      )}
                      <span className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10.5px] uppercase text-t2">
                        {cs.change_type}
                      </span>
                    </div>
                    <span className="font-mono text-[10.5px] text-t3">
                      {cs.proposed_by_actor || "ci"} &middot; {formatDate(cs.created_at)}
                    </span>
                  </div>
                </div>

                {/* Interfaces + Consumer Ack Progress */}
                <div className="mt-3.5 flex flex-wrap items-center justify-between gap-4 border-t border-line/70 pt-3">
                  <div className="flex flex-wrap items-center gap-2">
                    {(cs.changes ?? []).map((ch, idx) => (
                      <div key={idx} className="inline-flex flex-wrap items-center gap-1.5 rounded border border-line bg-bg px-2 py-0.5">
                        <ProtocolBadge protocol={ch.protocol} className="border-0 bg-transparent px-0 py-0" />
                        <span className="font-mono text-[11px] text-t1">{ch.interface_name}</span>
                        <span className="font-mono text-[10px] text-t3">
                          {ch.current_version ? `v${ch.current_version}→` : ""}v{ch.proposed_version}
                        </span>
                      </div>
                    ))}
                  </div>

                  <div className="flex items-center gap-4">
                    <div className="text-xs text-t2">
                      {consumers.length > 0 ? (
                        <>
                          Affects {consumers.slice(0, 3).join(", ")}
                          {consumers.length > 3 && ` and ${consumers.length - 3} more`}
                          <span className="text-t3"> · {formatCompact(totalCallsAtRisk)} calls</span>
                        </>
                      ) : "Caller coverage unknown"}
                    </div>
                    <ArrowRightIcon className="h-4 w-4 text-t3 transition-transform group-hover:translate-x-0.5 group-hover:text-accent" />
                  </div>
                </div>
              </Link>
            );
          })}
        </div>
      )}
      {!searching && isFetchNextPageError && error ? (
        <LoadError resource="older reviews" error={error} retry={fetchNextPage} />
      ) : !searching && hasNextPage && (
        <button
          type="button"
          onClick={() => fetchNextPage()}
          disabled={isFetchingNextPage}
          className="block w-full rounded-md border border-line py-2 text-xs text-accent hover:bg-bg-hover disabled:opacity-50"
        >
          {isFetchingNextPage ? "Loading…" : "Load older reviews"}
        </button>
      )}
    </div>
  );
}
