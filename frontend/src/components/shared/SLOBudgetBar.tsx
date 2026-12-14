import { cn } from "@/lib/utils";

interface Props {
  observedMs: number;
  budgetMs: number;
  label?: string;
  compact?: boolean;
  className?: string;
}

export function SLOBudgetBar({ observedMs, budgetMs, label = "p99 SLO", compact, className }: Props) {
  if (!budgetMs || budgetMs <= 0) return null;
  const ratio = observedMs / budgetMs;
  const pct = Math.min(100, Math.round(ratio * 100));
  const breached = observedMs > budgetMs;
  const tight = !breached && ratio >= 0.8;

  const barColor = breached ? "bg-red" : tight ? "bg-amber" : "bg-accent";
  const textColor = breached ? "text-red" : tight ? "text-amber" : "text-t2";

  return (
    <div className={cn("min-w-[140px]", className)}>
      <div className="mb-1 flex flex-wrap items-center justify-between gap-x-2 font-mono text-2xs">
        {!compact && <span className="uppercase tracking-wider text-t3">{label}</span>}
        <span className={cn("ml-auto font-medium", textColor)}>
          {Math.round(observedMs)}ms / {Math.round(budgetMs)}ms
          {breached && (
            <span className="ml-1 text-2xs text-red">
              (+{Math.round((ratio - 1) * 100)}%)
            </span>
          )}
        </span>
      </div>
      <div className="relative h-1.5 w-full overflow-hidden rounded-full bg-bg-surface ring-1 ring-inset ring-line">
        <div
          className={cn("h-full rounded-full transition-all duration-300", barColor)}
          style={{ width: `${Math.max(4, pct)}%` }}
        />
        {breached && (
          <div
            className="absolute inset-y-0 w-0.5 bg-t1/70"
            style={{ left: `${Math.max(15, Math.min(85, Math.round((budgetMs / observedMs) * 100)))}%` }}
            title={`SLO threshold: ${budgetMs}ms`}
          />
        )}
      </div>
    </div>
  );
}
