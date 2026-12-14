import { useState } from "react";
import { ProtocolBadge } from "@/components/shared/Badges";
import type { ChangeSet, CheckResult, InterfaceChange } from "@/lib/api";
import { rebaseConsumers } from "@/lib/rebase";
import { ConsumerMigrationPlan } from "./ConsumerMigrationPlan";
import { ContractSource } from "./ContractSource";
import { DiffChangeList } from "./DiffViewer";

function MergedInterface({ change }: { change: InterfaceChange }) {
  const [view, setView] = useState<"spec" | "diff" | null>(null);
  const changes = change.diff?.changes ?? [];
  const unchanged = change.current_version && !changes.length;
  return (
    <section className="min-w-0 space-y-2 rounded-lg border border-line p-3">
      <div className="flex flex-wrap items-center gap-2 font-mono">
        <ProtocolBadge protocol={change.protocol} />
        <h4 className="font-semibold text-t1">{change.interface_name}</h4>
        {unchanged ? <span>v{change.current_version} · Unchanged</span> : (
          <span>{change.current_version ? `v${change.current_version}` : "Initial"} &rarr;{" "}
            <span className="text-accent">v{change.proposed_version}</span>
          </span>
        )}
        {!!change.diff?.breaking_count && <span className="text-red">{change.diff.breaking_count} breaking</span>}
      </div>
      {!unchanged && change.diff?.summary && <p>{change.diff.summary}</p>}
      <div className="flex flex-wrap gap-x-4 gap-y-1 font-medium text-accent">
        {change.raw_spec && (
          <button type="button" className="py-1 hover:underline" aria-expanded={view === "spec"}
            onClick={() => setView(view === "spec" ? null : "spec")}>
            {view === "spec" ? "Hide" : "View"} merged specification
          </button>
        )}
        {!!changes.length && (
          <button type="button" className="py-1 hover:underline" aria-expanded={view === "diff"}
            onClick={() => setView(view === "diff" ? null : "diff")}>
            {view === "diff" ? "Hide changes" : "Compare with active"} ({changes.length})
          </button>
        )}
      </div>
      {view === "diff" && <DiffChangeList changes={changes} />}
      {view === "spec" && change.raw_spec && (
        <>
          <ContractSource protocol={change.protocol} spec={change.raw_spec} />
          {change.compatibility_mode && <p>Compatibility · {change.compatibility_mode}</p>}
          <p>Service guarantees{!change.guarantees && " · None"}</p>
          {change.guarantees && (
            <pre tabIndex={0} className="max-h-44 overflow-auto whitespace-pre-wrap rounded-md bg-bg p-2 font-mono text-[11px] text-t1">
              {JSON.stringify(change.guarantees, null, 2)}
            </pre>
          )}
        </>
      )}
    </section>
  );
}

export function RebaseCheck({ review, check }: { review: ChangeSet; check: CheckResult }) {
  const affected = check.affected_services ?? [];
  const { added, retained, removed } = rebaseConsumers(review.affected_services ?? [], affected);
  const blocking = affected.filter((svc) => svc.blocking).length;
  const gaps = check.coverage_gaps ?? [];
  return (
    <div className="space-y-4 text-t2">
      <section className="space-y-2">
        <h3 className="font-semibold text-t1">Merged interfaces</h3>
        {(check.changes ?? []).map((change) => (
          <MergedInterface key={change.interface_name} change={change} />
        ))}
      </section>
      <section className="space-y-2">
        <h3 className="font-semibold text-t1">Affected consumers ({affected.length})</h3>
        {gaps.length > 0 && (
          <p className="rounded-md bg-amber-dim p-2 text-amber">
            Identify the callers before publication for <code>{gaps.join(", ")}</code>.
          </p>
        )}
        {!blocking && (
          <p className={check.requires_proposal ? "text-amber" : "text-t2"}>
            No blocking consumers identified. Verify caller coverage before publishing.
          </p>
        )}
        {affected.length > 0 && (
          <ul aria-label="Affected consumers after rebase" tabIndex={0} className="max-h-64 divide-y divide-line overflow-y-auto rounded-lg border border-line">
            {[...added, ...retained].map((consumer, index) => (
              <li key={consumer.service_id} className="p-3">
                <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                  <span className="font-mono font-semibold text-t1">{consumer.service_name}</span>
                  {index < added.length && <span className="text-accent">Newly affected</span>}
                  {consumer.owner_team_name && <span>{consumer.owner_team_name}</span>}
                  <span className="font-medium">{consumer.blocking ? "Approval required" : "Informational"}</span>
                </div>
                <ConsumerMigrationPlan change={review} consumer={consumer} canShare={false} />
              </li>
            ))}
          </ul>
        )}
        {removed.length > 0 && (
          <p>No longer affected · <span className="font-mono text-t1">{removed.map((svc) => svc.service_name).join(", ")}</span></p>
        )}
      </section>
    </div>
  );
}
