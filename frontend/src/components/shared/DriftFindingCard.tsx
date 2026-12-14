import { useId } from "react";
import { Link } from "react-router-dom";
import type { DriftFinding } from "@/lib/api";
import { promotionFor, type Promote } from "@/lib/relationships";
import { cn, driftKindLabel, formatCompact } from "@/lib/utils";
import { SeverityBadge } from "./Badges";
import { SLOBudgetBar } from "./SLOBudgetBar";

export function DriftFindingCard({ finding, onPromote, inService = false }: {
  finding: DriftFinding;
  onPromote?: Promote;
  inService?: boolean;
}) {
  const description = useId();
  const promotion = promotionFor(finding);
  const scope = finding.interface_name || finding.interface_id;
  const servicePath = `/services/${encodeURIComponent(finding.service_id)}`;
  const budget = finding.observed_p99_ms != null && finding.expected_p99_ms != null &&
    finding.expected_p99_ms > 0 && (
      <SLOBudgetBar observedMs={finding.observed_p99_ms} budgetMs={finding.expected_p99_ms} className="w-52 max-w-full" />
    );

  return (
    <article className={cn(
      "flex flex-wrap items-center justify-between gap-4 rounded-xl border border-line bg-bg-raised p-4 [overflow-wrap:anywhere]",
      finding.severity === "breaking" && "border-l-2 border-l-red",
      finding.severity === "warning" && "border-l-2 border-l-amber",
    )}>
      <div id={description} className="min-w-0 flex-auto basis-64 space-y-1.5">
        <div className="flex flex-wrap items-center gap-2">
          <SeverityBadge severity={finding.severity} />
          <span className="rounded border border-amber/25 bg-amber-dim px-2 py-0.5 font-mono text-[10px] uppercase tracking-wider text-amber">
            {driftKindLabel(finding.kind)}
          </span>
          {!inService && (
            <Link to={servicePath} className="font-mono text-xs font-semibold text-t1 hover:text-accent">
              {finding.service_name}
            </Link>
          )}
          {finding.operation_key && (
            <code className="rounded bg-bg-surface px-2 py-0.5 text-[11px] text-accent">{finding.operation_key}</code>
          )}
        </div>
        <p className="text-xs text-t2">{finding.message}</p>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[11px] text-t2">
          {scope && <span>Interface · <span className="text-t1">{scope}</span></span>}
          {finding.consumer_name && (
            <span>
              Consumer ·{" "}
              {finding.consumer_service_id ? (
                <Link to={`/services/${encodeURIComponent(finding.consumer_service_id)}?tab=dependencies`}
                  className="text-t1 hover:text-accent hover:underline">
                  {finding.consumer_name}
                </Link>
              ) : finding.consumer_name}
            </span>
          )}
          {!!finding.observed_calls && (
            <span>{formatCompact(finding.observed_calls)} observed {finding.observed_calls === 1 ? "call" : "calls"}</span>
          )}
        </div>
        {promotion?.status === "blocked" && (
          <p className="text-xs text-amber">Cannot promote · {promotion.message}</p>
        )}
      </div>
      {(!inService || budget || promotion?.status === "available") && (
        <div className="flex max-w-full flex-wrap items-center gap-3">
          {budget}
          {promotion?.status === "available" && (
            <button type="button" disabled={!onPromote} aria-describedby={description}
              onClick={() => onPromote?.(promotion.request)}
              className="rounded-md border border-accent/40 bg-accent-dim px-3 py-1.5 font-mono text-[11px] font-medium text-accent hover:bg-accent-mid disabled:opacity-50">
              {inService ? "Promote to Declared" : "Promote to Declared Dependency"}
            </button>
          )}
          {!inService && (
            <Link to={`${servicePath}?tab=drift`} aria-describedby={description}
              className="rounded-md border border-line bg-bg px-2.5 py-1.5 font-mono text-[11px] text-t2 hover:border-line-strong hover:text-t1">
              Inspect &rarr;
            </Link>
          )}
        </div>
      )}
    </article>
  );
}
