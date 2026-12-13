import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { ProtocolBadge, StatusBadge } from "@/components/shared/Badges";
import { EmptyState, Skeleton } from "@/components/shared/EmptyState";
import { ArrowRightIcon } from "@/components/shared/Icons";
import { cn, formatCompact, formatDate } from "@/lib/utils";

type FilterTab = "all" | "pending" | "published" | "withdrawn";

export function ChangeSetsPage() {
  const [statusTab, setStatusTab] = useState<FilterTab>("all");

  const { data, isLoading } = useQuery({
    queryKey: ["changesets"],
    queryFn: () => api.listChangeSets({ limit: 150 }),
  });

  const all = data?.changesets ?? [];

  const counts = useMemo(
    () => ({
      all: all.length,
      pending: all.filter((c) => c.status === "pending").length,
      published: all.filter((c) => c.status === "published").length,
      withdrawn: all.filter((c) => c.status === "withdrawn" || c.status === "rejected").length,
    }),
    [all],
  );

  const filtered = useMemo(() => {
    if (statusTab === "all") return all;
    if (statusTab === "withdrawn") {
      return all.filter((c) => c.status === "withdrawn" || c.status === "rejected");
    }
    return all.filter((c) => c.status === statusTab);
  }, [all, statusTab]);

  return (
    <div className="space-y-5 animate-enter">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold text-t1">ChangeSets</h1>
          <p className="text-xs text-t3">
            Atomic breaking-change proposals coordinating downstream service acknowledgments before contract publication.
          </p>
        </div>

        {/* Status Filter Tabs */}
        <div className="flex items-center rounded-lg border border-line bg-bg-raised p-1">
          {(["all", "pending", "published", "withdrawn"] as const).map((tab) => (
            <button
              key={tab}
              type="button"
              onClick={() => setStatusTab(tab)}
              className={cn(
                "flex items-center gap-1.5 rounded-md px-3 py-1.5 font-mono text-[11px] capitalize transition-colors",
                statusTab === tab
                  ? "bg-accent-dim text-accent"
                  : "text-t3 hover:text-t2",
              )}
            >
              <span>{tab}</span>
              <span className="rounded bg-bg-surface px-1.5 py-px text-[10px] text-t2">
                {counts[tab]}
              </span>
            </button>
          ))}
        </div>
      </div>

      {isLoading ? (
        <div className="space-y-3">
          {Array.from({ length: 3 }).map((_, i) => (
            <Skeleton key={i} className="h-28 w-full rounded-xl" />
          ))}
        </div>
      ) : filtered.length === 0 ? (
        <EmptyState
          title={`No ${statusTab === "all" ? "" : statusTab} ChangeSets`}
          description="When a breaking OpenAPI, gRPC, GraphQL, or SLO contract change affects downstream consumers, Tessera creates an atomic ChangeSet here."
        />
      ) : (
        <div className="space-y-3">
          {filtered.map((cs) => {
            const breakingCount = (cs.changes ?? []).reduce(
              (sum, ch) => sum + (ch.diff?.breaking_count ?? 0),
              0,
            );
            const affectedCount = cs.affected_services?.length ?? 0;
            const totalCallsAtRisk = (cs.affected_services ?? []).reduce(
              (sum, a) => sum + (a.observed_calls || 0),
              0,
            );
            const progressPct =
              cs.status === "published" ? 100 : cs.status === "pending" ? 35 : 0;

            return (
              <Link
                key={cs.id}
                to={`/changesets/${cs.id}`}
                className="group block rounded-xl border border-line bg-bg-raised p-4 transition-colors hover:border-line-strong"
              >
                <div className="flex flex-wrap items-start justify-between gap-3">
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

                  <div className="flex shrink-0 flex-col items-end gap-1.5">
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
                      <div key={idx} className="inline-flex items-center gap-1.5 rounded border border-line bg-bg px-2 py-0.5">
                        <ProtocolBadge protocol={ch.protocol} className="border-0 bg-transparent px-0 py-0" />
                        <span className="font-mono text-[11px] text-t1">{ch.interface_name}</span>
                        <span className="font-mono text-[10px] text-t3">
                          {ch.current_version ? `v${ch.current_version}→` : ""}v{ch.proposed_version}
                        </span>
                      </div>
                    ))}
                  </div>

                  <div className="flex items-center gap-4">
                    <div className="w-44">
                      <div className="flex items-center justify-between font-mono text-[10px] text-t3">
                        <span>{affectedCount} consumer(s)</span>
                        <span>{formatCompact(totalCallsAtRisk)} calls</span>
                      </div>
                      <div className="mt-1 h-1.5 w-full overflow-hidden rounded-full bg-bg-surface">
                        <div
                          className={cn(
                            "h-full rounded-full transition-all",
                            cs.status === "published"
                              ? "bg-green"
                              : cs.status === "pending"
                                ? "bg-amber"
                                : "bg-t3",
                          )}
                          style={{ width: `${progressPct}%` }}
                        />
                      </div>
                    </div>
                    <ArrowRightIcon className="h-4 w-4 text-t3 transition-transform group-hover:translate-x-0.5 group-hover:text-accent" />
                  </div>
                </div>
              </Link>
            );
          })}
        </div>
      )}
    </div>
  );
}
