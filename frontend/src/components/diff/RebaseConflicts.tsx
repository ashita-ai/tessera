import { useId, useRef } from "react";
import type { RebaseChoices, RebaseConflict, RebaseOverlap, RebaseValue } from "@/lib/api";
import { resolutionProgress, selectedValue } from "@/lib/rebase";
import { cn } from "@/lib/utils";

function Fragment({ id, value }: { id: string; value: string | null }) {
  if (value === null) return <p id={id} className="italic text-t3">Absent</p>;
  return (
    <pre id={id} tabIndex={value.length > 200 || value.includes("\n") ? 0 : undefined}
      className="max-h-40 overflow-auto whitespace-pre-wrap font-mono text-[11px] text-t1">{value}</pre>
  );
}

interface ResolutionProps {
  conflicts: RebaseConflict[];
  choices: RebaseChoices;
  onChoose: (conflict: RebaseConflict, path: string, value: RebaseValue) => void;
  onPreview: () => void;
  busy: boolean;
}

function Overlap({ overlap, value, onChoose, manual }: {
  overlap: RebaseOverlap;
  value?: RebaseValue;
  onChoose: (value: RebaseValue) => void;
  manual: boolean;
}) {
  const group = useId();
  return (
    <fieldset data-unresolved={value ? undefined : true} className="min-w-0 space-y-1">
      <legend className="max-w-full whitespace-pre-wrap font-mono text-xs text-t1">
        {overlap.path || "Document root"}
      </legend>
      <div className="grid min-w-0 gap-2 sm:grid-cols-3">
        <div className="min-w-0 rounded-md border border-line bg-bg p-2.5">
          <p className="mb-1 text-t2">Reviewed base</p>
          <Fragment id={group + "-base"} value={overlap.base} />
        </div>
        {(["active", "proposed"] as const).map((side) => (
          <div key={side} className={cn("min-w-0 rounded-md border p-2.5",
            value === side ? "border-accent bg-accent-dim" : "border-line-strong bg-bg")}>
            {manual ? (
              <p className="mb-1 text-t2">{side === "active" ? "Active" : "Proposed"}</p>
            ) : (
              <label className="mb-1 flex cursor-pointer items-center gap-1.5 font-medium text-t1">
                <input
                  type="radio"
                  name={group}
                  value={side}
                  checked={value === side}
                  onChange={() => onChoose(side)}
                  aria-describedby={group + "-" + side}
                  className="accent-[var(--accent)]"
                />
                {side === "active" ? "Keep active" : "Use proposed"}
              </label>
            )}
            <Fragment id={group + "-" + side} value={overlap[side]} />
          </div>
        ))}
      </div>
    </fieldset>
  );
}

export function RebaseConflicts({ conflicts, choices, onChoose, onPreview, busy }: ResolutionProps) {
  const container = useRef<HTMLDivElement>(null);
  const { total, resolved, manual, complete } = resolutionProgress(conflicts, choices);
  const findRemaining = () => {
    const input = container.current?.querySelector<HTMLInputElement>("[data-unresolved] input");
    input?.focus({ preventScroll: true });
    input?.scrollIntoView({ block: "center" });
  };
  return (
    <div ref={container} className="space-y-4">
      <p className="text-t2">
        {manual ? "This review needs a manual merge. Compare the current contracts with the original proposal, then submit a new change."
          : "Choose the value to keep at each JSON pointer. Each option shows the whole YAML value. Choosing Absent omits the key."}
      </p>
      {conflicts.map((conflict) => (
        <section key={conflict.interface_name} className="space-y-3">
          <div>
            <h4 className="font-mono font-semibold text-t1">{conflict.interface_name}</h4>
            <p className="text-amber">{conflict.message}</p>
          </div>
          {conflict.overlaps?.map((overlap) => (
            <Overlap key={overlap.path} overlap={overlap} manual={manual}
              value={selectedValue(choices, conflict, overlap.path)}
              onChoose={(value) => onChoose(conflict, overlap.path, value)} />
          ))}
        </section>
      ))}
      {!manual && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-line pt-3">
          <span role="status" className="text-t2">{resolved} of {total} choices made</span>
          {!complete && (
            <button type="button" className="py-1 text-accent hover:underline" onClick={findRemaining}>
              Find unanswered choice
            </button>
          )}
          <button type="button" disabled={busy || !complete} onClick={onPreview}
            className="rounded-md bg-accent px-3 py-2 font-semibold text-bg disabled:cursor-not-allowed disabled:opacity-50">
            Preview merged result
          </button>
        </div>
      )}
    </div>
  );
}
