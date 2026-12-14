import { invalidateDependencies } from "@/lib/queryInvalidation";
import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type DriftFindingKind } from "@/lib/api";
import { SeverityBadge } from "@/components/shared/Badges";
import { SLOBudgetBar } from "@/components/shared/SLOBudgetBar";
import { EmptyState, LoadError, Skeleton } from "@/components/shared/EmptyState";
import { useToast } from "@/components/shared/Toast";
import { cn, driftKindLabel, extractErrorMessage, formatCompact, formatTimestamp } from "@/lib/utils";

const DRIFT_KINDS: Array<{ id: "all" | DriftFindingKind; label: string }> = [
  { id: "all", label: "All Findings" },
  { id: "shadow_operation", label: "Shadow Operations" },
  { id: "zombie_operation", label: "Zombie Endpoints" },
  { id: "undeclared_consumer", label: "Undeclared Consumers" },
  { id: "stale_dependency", label: "Stale Dependencies" },
  { id: "slo_breach", label: "SLO Breaches" },
];

export function DriftPage() {
  const qc = useQueryClient();
  const toast = useToast();
  const [kindFilter, setKindFilter] = useState<"all" | DriftFindingKind>("all");

  const { data, isLoading, error, refetch } = useQuery({
    queryKey: ["drift"],
    queryFn: () => api.drift(),
  });

  const promoteMut = useMutation({
    mutationFn: api.promoteEdge,
    onSuccess: () => {
      invalidateDependencies(qc);
      toast.success("Promoted to declared dependency", "Edge is now verified in the service graph.");
    },
    onError: (err) => toast.error("Promote failed", extractErrorMessage(err)),
  });

  const findings = useMemo(() => data?.findings ?? [], [data]);

  const counts = useMemo(() => {
    const c: Record<string, number> = { all: findings.length };
    for (const f of findings) {
      c[f.kind] = (c[f.kind] ?? 0) + 1;
    }
    return c;
  }, [findings]);

  const filtered = useMemo(
    () => (kindFilter === "all" ? findings : findings.filter((f) => f.kind === kindFilter)),
    [findings, kindFilter],
  );

  return (
    <div className="space-y-5 animate-enter">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold text-t1">Drift &amp; Shadow APIs</h1>
          <p className="text-xs text-t3">
            Continuous reconciliation between published service contracts, declared dependencies, and live OTLP telemetry.
          </p>
        </div>
        {data?.generated_at && (
          <span className="font-mono text-[11px] text-t3">
            Analyzed {formatTimestamp(data.generated_at)}
          </span>
        )}
      </div>

      {/* 5-Kind Filter Pills */}
      <div className="flex flex-wrap items-center gap-2">
        {DRIFT_KINDS.map((k) => {
          const count = counts[k.id] ?? 0;
          const active = kindFilter === k.id;
          return (
            <button
              key={k.id}
              type="button"
              aria-pressed={active}
              onClick={() => setKindFilter(k.id)}
              className={cn(
                "inline-flex items-center gap-2 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors",
                active
                  ? "border-accent/40 bg-accent-dim text-accent"
                  : "border-line bg-bg-raised text-t2 hover:border-line-strong hover:text-t1",
              )}
            >
              <span>{k.label}</span>
              <span
                className={cn(
                  "rounded-full px-1.5 py-px font-mono text-[10px]",
                  count > 0 && k.id === "slo_breach"
                    ? "bg-red-dim text-red"
                    : count > 0 && k.id !== "all"
                      ? "bg-amber-dim text-amber"
                      : "bg-bg-surface text-t3",
                )}
              >
                {count}
              </span>
            </button>
          );
        })}
      </div>

      {/* Findings List */}
      {isLoading ? (
        <div className="space-y-2.5">
          {Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-24 w-full rounded-xl" />
          ))}
        </div>
      ) : error ? (
        <LoadError resource="drift findings" error={error} retry={refetch} />
      ) : filtered.length === 0 ? (
        <EmptyState
          title={kindFilter === "all" ? "No drift detected" : "No findings in this category"}
          action={kindFilter === "all" ? (
            <Link to="/discovery#otlp" className="text-xs text-accent hover:underline">Connect or simulate traffic &rarr;</Link>
          ) : (
            <button type="button" className="text-xs text-accent hover:underline" onClick={() => setKindFilter("all")}>
              Show all findings
            </button>
          )}
          description={
            kindFilter === "all"
              ? "No discrepancies found in the available data. Connect traces and contracts to check coverage."
              : `No ${driftKindLabel(kindFilter).toLowerCase()} findings right now.`
          }
        />
      ) : (
        <div className="space-y-2.5">
          {filtered.map((f, idx) => (
            <div
              key={`${f.kind}-${f.service_id}-${f.operation_key}-${idx}`}
              className={cn(
                "flex flex-wrap items-center justify-between gap-4 rounded-xl border border-line bg-bg-raised p-4 transition-colors hover:border-line-strong",
                f.severity === "breaking" && "border-l-2 border-l-red",
                f.severity === "warning" && "border-l-2 border-l-amber",
              )}
            >
              <div className="min-w-0 flex-1 space-y-1.5">
                <div className="flex flex-wrap items-center gap-2">
                  <SeverityBadge severity={f.severity} />
                  <span className="rounded border border-amber/25 bg-amber-dim px-2 py-0.5 font-mono text-[10px] uppercase tracking-wider text-amber">
                    {driftKindLabel(f.kind)}
                  </span>
                  <Link
                    to={`/services/${f.service_id}`}
                    className="font-mono text-xs font-semibold text-t1 hover:text-accent"
                  >
                    {f.service_name}
                  </Link>
                  {f.operation_key && (
                    <span className="rounded bg-bg-surface px-2 py-0.5 font-mono text-[11px] text-accent">
                      {f.operation_key}
                    </span>
                  )}
                </div>

                <p className="text-xs text-t2">{f.message}</p>

                <div className="flex flex-wrap items-center gap-3 font-mono text-[10.5px] text-t3">
                  {f.consumer_name && (
                    <span>
                      Consumer:{" "}
                      {f.consumer_service_id ? (
                        <Link
                          to={`/services/${f.consumer_service_id}?tab=dependencies`}
                          className="text-t1 hover:text-accent"
                        >
                          {f.consumer_name}
                        </Link>
                      ) : (
                        <span className="text-t1">{f.consumer_name}</span>
                      )}
                    </span>
                  )}
                  {f.observed_calls != null && f.observed_calls > 0 && (
                    <span>{formatCompact(f.observed_calls)} observed calls</span>
                  )}
                </div>
              </div>

              <div className="flex shrink-0 items-center gap-3">
                {f.observed_p99_ms != null && f.expected_p99_ms != null && f.expected_p99_ms > 0 && (
                  <SLOBudgetBar
                    observedMs={f.observed_p99_ms}
                    budgetMs={f.expected_p99_ms}
                    className="w-52"
                  />
                )}

                {f.kind === "undeclared_consumer" && f.consumer_service_id && (
                  <button
                    type="button"
                    disabled={promoteMut.isPending}
                    onClick={() =>
                      promoteMut.mutate({
                        consumer_service_id: f.consumer_service_id!,
                        producer_service_id: f.service_id,
                        operation_key: f.operation_key,
                      })
                    }
                    className="rounded-md border border-accent/40 bg-accent-dim px-3 py-1.5 font-mono text-[11px] font-medium text-accent transition-colors hover:bg-accent-mid disabled:opacity-50"
                  >
                    Promote to Declared Dependency
                  </button>
                )}

                <Link
                  to={`/services/${f.service_id}?tab=drift`}
                  className="rounded-md border border-line bg-bg px-2.5 py-1.5 font-mono text-[10.5px] text-t2 hover:border-line-strong hover:text-t1"
                >
                  Inspect &rarr;
                </Link>
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
