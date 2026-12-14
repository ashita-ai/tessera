import { usePromoteDependency } from "@/lib/usePromoteDependency";
import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, type DriftFindingKind } from "@/lib/api";
import { DriftFindingCard } from "@/components/shared/DriftFindingCard";
import { EmptyState, LoadError, Skeleton } from "@/components/shared/EmptyState";
import { cn, driftKindLabel, formatTimestamp } from "@/lib/utils";

const DRIFT_KINDS: Array<{ id: "all" | DriftFindingKind; label: string }> = [
  { id: "all", label: "All Findings" },
  { id: "shadow_operation", label: "Shadow Operations" },
  { id: "zombie_operation", label: "Zombie Endpoints" },
  { id: "undeclared_consumer", label: "Undeclared Consumers" },
  { id: "stale_dependency", label: "Stale Dependencies" },
  { id: "slo_breach", label: "SLO Breaches" },
];

export function DriftPage() {
  const [kindFilter, setKindFilter] = useState<"all" | DriftFindingKind>("all");

  const { data, isLoading, error, refetch } = useQuery({
    queryKey: ["drift"],
    queryFn: () => api.drift(),
  });

  const promoteMut = usePromoteDependency();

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
            <DriftFindingCard key={`${f.kind}-${f.service_id}-${f.interface_id}-${f.operation_key}-${idx}`}
              finding={f} onPromote={promoteMut.isPending ? undefined : promoteMut.mutate} />
          ))}
        </div>
      )}
    </div>
  );
}
