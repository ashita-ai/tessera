import { useState } from "react";
import { CopyIcon } from "@/components/shared/Icons";
import { checkAction, contractLocation, findingLabel, formatCheck, skipsPublication, type SourceCheck } from "@/lib/scanReport";
import { cn } from "@/lib/utils";

export function ScanFinding({ check, imported }: { check: SourceCheck; imported: boolean }) {
  const [copyState, setCopyState] = useState<"ready" | "copied" | "manual">("ready");
  const invalid = skipsPublication(check);
  const contract = contractLocation(check);
  const action = checkAction(check);
  const callers = check.callers ?? [];
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(formatCheck(check));
      setCopyState("copied");
    } catch {
      setCopyState("manual");
    }
  };

  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-x-2">
        <h4 className="flex flex-wrap items-center gap-1.5 font-medium text-t1">
          <span className={cn("rounded px-1.5 py-0.5 text-[11px]", invalid ? "bg-red-dim text-red" : "bg-amber-dim text-amber")}>
            {invalid ? (imported ? "Publication skipped" : "Blocks publication") : "Advisory"}
          </span>
          {findingLabel(check.code)}
        </h4>
        <button
          type="button"
          onClick={copy}
          aria-label={`Copy check for ${check.operation || check.spec_path || check.service_name || check.code}`}
          className="inline-flex shrink-0 items-center gap-1 py-1 text-[11px] text-accent hover:underline"
        >
          <CopyIcon className="h-3 w-3" />
          <span role="status">{copyState === "copied" ? "Copied" : "Copy check"}</span>
        </button>
      </div>
      {(check.service_name || check.operation) && (
        <p className="font-mono text-[11px] text-t1">{check.service_name} {check.operation}</p>
      )}
      <p>{check.message}</p>
      {action && <p className="text-t1">{action}</p>}
      {check.location && <p>Source <code className="select-all text-t1">{check.location}</code></p>}
      {contract && <p>Contract <code className="select-all text-t1">{contract}</code></p>}
      {callers.length > 0 && (
        <details open={callers.length <= 3}>
          <summary className="cursor-pointer text-accent">
            {callers.length} caller {callers.length === 1 ? "location" : "locations"} in source
          </summary>
          <ul className="max-h-36 space-y-1 overflow-y-auto pl-2" tabIndex={0} aria-label="Caller locations">
            {callers.map(({ consumer, evidence }, i) => (
              <li key={i}>{consumer} · <code className="select-all text-t1">{evidence}</code></li>
            ))}
          </ul>
        </details>
      )}
      {copyState === "manual" && (
        <label className="block text-amber">
          Clipboard unavailable. Select and copy this check.
          <textarea
            autoFocus
            readOnly
            rows={5}
            onFocus={(event) => event.currentTarget.select()}
            className="mt-1 w-full rounded border border-line bg-bg p-2 text-xs text-t1"
            value={formatCheck(check)}
          />
        </label>
      )}
    </>
  );
}
