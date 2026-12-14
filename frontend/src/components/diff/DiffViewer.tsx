import { useState } from "react";
import type { DiffChange, InterfaceChange } from "@/lib/api";
import { DirectionBadge, ProtocolBadge, SeverityBadge } from "@/components/shared/Badges";
import { cn } from "@/lib/utils";
import { AffectedOperations } from "./AffectedOperations";

export function DiffChangeList({ changes }: { changes: DiffChange[] }) {
  if (!changes || changes.length === 0) {
    return (
      <div className="rounded-lg border border-line bg-bg px-4 py-6 text-center text-xs text-t3">
        No semantic or wire-level changes detected.
      </div>
    );
  }

  return (
    <div className="min-w-0 divide-y divide-line overflow-hidden rounded-lg border border-line bg-bg [overflow-wrap:anywhere]">
      {changes.map((ch, idx) => (
        <div
          key={`${ch.code}-${ch.path}-${idx}`}
          className={cn(
            "px-4 py-3 transition-colors hover:bg-bg-raised/70",
            ch.severity === "breaking" && "border-l-2 border-l-red",
            ch.severity === "warning" && "border-l-2 border-l-amber",
            ch.severity === "info" && "border-l-2 border-l-accent/60",
          )}
        >
          <div className="flex flex-wrap items-center gap-2">
            <SeverityBadge severity={ch.severity} />
            <DirectionBadge direction={ch.direction} />
            <span className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10.5px] text-t1">
              {ch.code}
            </span>
            {ch.operation && (
              <span className="font-mono text-[11px] text-accent">{ch.operation}</span>
            )}
            <span className="ml-auto font-mono text-[10.5px] text-t3">{ch.path}</span>
          </div>

          <p className="mt-1.5 text-[13px] text-t2">{ch.message}</p>

          {ch.suggestion && (
            <p className="mt-2 rounded-md border border-accent/20 bg-accent-dim px-3 py-2 text-xs leading-relaxed text-t1">
              <span className="mr-2 font-semibold text-accent">Suggested fix</span>
              {ch.suggestion}
            </p>
          )}

          {(!!ch.locations?.length || !!ch.affected_operations?.length) && (
            <AffectedOperations change={ch} />
          )}

          {(ch.old_value || ch.new_value) && (
            <div className="mt-2 flex flex-wrap items-center gap-2 font-mono text-[11px]">
              {ch.old_value && (
                <span className="rounded border border-red/25 bg-red-dim px-2 py-0.5 text-red">
                  &minus; {ch.old_value}
                </span>
              )}
              {ch.old_value && ch.new_value && <span className="text-t3">&rarr;</span>}
              {ch.new_value && (
                <span className="rounded border border-green/25 bg-green/10 px-2 py-0.5 text-green">
                  + {ch.new_value}
                </span>
              )}
            </div>
          )}
        </div>
      ))}
    </div>
  );
}

export function InterfaceChangeCard({ change }: { change: InterfaceChange }) {
  const [showRaw, setShowRaw] = useState(false);

  return (
    <div className="min-w-0 rounded-xl border border-line bg-bg-raised p-4 [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2.5">
          <ProtocolBadge protocol={change.protocol} />
          <h3 className="font-mono text-sm font-semibold text-t1">{change.interface_name}</h3>
          <span className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[11px] text-t2">
            {change.current_version ? `v${change.current_version}` : "initial"} &rarr;{" "}
            <span className="text-accent">v{change.proposed_version}</span>
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {change.diff.breaking_count > 0 && (
            <span className="rounded border border-red/30 bg-red-dim px-2 py-0.5 font-mono text-[10px] text-red">
              {change.diff.breaking_count} breaking
            </span>
          )}
          {change.diff.warning_count > 0 && (
            <span className="rounded border border-amber/30 bg-amber-dim px-2 py-0.5 font-mono text-[10px] text-amber">
              {change.diff.warning_count} warn
            </span>
          )}
          {change.raw_spec && (
            <button
              type="button"
              onClick={() => setShowRaw((v) => !v)}
              className="rounded-md border border-line bg-bg px-2.5 py-1 font-mono text-[10.5px] text-t2 transition-colors hover:border-line-strong hover:text-t1"
            >
              {showRaw ? "Hide Raw Spec" : "View Raw Spec"}
            </button>
          )}
        </div>
      </div>

      {change.diff.summary && (
        <p className="mt-2 text-xs text-t2">{change.diff.summary}</p>
      )}

      <div className="mt-3">
        <DiffChangeList changes={change.diff.changes ?? []} />
      </div>

      {showRaw && change.raw_spec && (
        <div className="mt-3 overflow-hidden rounded-lg border border-line bg-bg">
          <div className="flex items-center justify-between border-b border-line px-3 py-1.5">
            <span className="font-mono text-[10px] uppercase tracking-wider text-t3">
              Proposed {change.protocol} specification
            </span>
          </div>
          <pre className="max-h-80 overflow-auto p-3.5 font-mono text-[11.5px] leading-relaxed text-t2">
            {change.raw_spec}
          </pre>
        </div>
      )}
    </div>
  );
}
