import { useState } from "react";
import type { AffectedService, ChangeSet } from "@/lib/api";
import { formatMigrationPlan, migrationTarget } from "@/lib/migrationPlan";
import { CopyIcon } from "@/components/shared/Icons";
import { useToast } from "@/components/shared/Toast";

interface Props {
  change: ChangeSet;
  consumer: AffectedService;
  canShare: boolean;
}

export function ConsumerMigrationPlan({ change, consumer, canShare }: Props) {
  const toast = useToast();
  const [manualCopy, setManualCopy] = useState(false);
  const steps = consumer.migration_steps;
  if (!steps?.length) {
    // Older proposals only stored a summary.
    return (
      <div className="mt-2 space-y-2 [overflow-wrap:anywhere]">
        <div className="flex flex-wrap gap-1">
          {consumer.affected_operations?.map((op) => (
            <span key={op} className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t2">
              {op}
            </span>
          ))}
        </div>
        {consumer.reason && <p className="text-xs leading-relaxed text-t2">{consumer.reason}</p>}
      </div>
    );
  }

  const plan = () => formatMigrationPlan(change, consumer, window.location.origin);
  const copyPlan = async () => {
    try {
      await navigator.clipboard.writeText(plan());
      setManualCopy(false);
      toast.success(`Copied migration plan for ${consumer.service_name}`);
    } catch {
      setManualCopy(true);
    }
  };

  return (
    <section className="mt-3 space-y-2 [overflow-wrap:anywhere]">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-xs font-semibold text-t1">Migration plan</h3>
        {canShare && (
          <button
            type="button"
            aria-label={`Copy migration plan for ${consumer.service_name}`}
            className="flex items-center gap-1 rounded border border-line px-2 py-1 text-[11px] text-accent hover:bg-bg-hover"
            onClick={copyPlan}
          >
            <CopyIcon className="h-3 w-3" /> Copy plan
          </button>
        )}
      </div>
      {canShare && manualCopy && (
        <label className="block text-[11px] text-amber">
          Clipboard unavailable. Select and copy the plan below.
          <textarea
            readOnly
            autoFocus
            rows={5}
            onFocus={(event) => event.currentTarget.select()}
            className="mt-1 w-full rounded border border-line bg-bg-raised p-2 text-xs text-t1"
            value={plan()}
          />
        </label>
      )}
      <ol className="max-h-72 divide-y divide-line overflow-y-auto text-xs leading-relaxed">
        {steps.map((step, index) => (
          <li key={index} className="space-y-1 py-2 first:pt-0 last:pb-0">
            <p className="font-mono text-[11px] text-t2">{migrationTarget(step)}</p>
            <p className="text-t2">{step.message}</p>
            <p className="text-t1">{step.action}</p>
          </li>
        ))}
      </ol>
    </section>
  );
}
