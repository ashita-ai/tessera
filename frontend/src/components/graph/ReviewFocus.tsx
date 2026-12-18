import { useState } from "react";
import type { ReviewBrief } from "@/lib/api";
import { lineLabel } from "@/lib/impact";
import { CopyIcon } from "@/components/shared/Icons";
import { useToast } from "@/components/shared/Toast";

// Copy only the bounded report, never the raw specification or parser output.
export function ReviewFocus({ brief }: { brief: ReviewBrief }) {
  const toast = useToast();
  const [manual, setManual] = useState(false);
  const lead = brief.findings[0];
  const evidence = lead?.evidence?.find(row => row.possible_read) ?? lead?.evidence?.[0];
  const operation = evidence?.operation || lead?.operation;
  const site = evidence?.decode || evidence?.call || (lead?.path && !lead.summary.includes(lead.path) ? lead.path : undefined);
  const routesPending = brief.coverage.route_check === "not_requested";
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(JSON.stringify(brief));
      setManual(false);
      toast.success("Review brief copied", routesPending ? "HTTP routes were not checked." : "Includes source references and check coverage.");
    } catch {
      setManual(true);
    }
  };
  return (
    <section aria-label="Review brief" className="space-y-2 rounded-lg border border-accent/30 bg-accent-dim px-4 py-3 [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-40 flex-1">
          <h3 className="font-semibold text-accent">{lead ? "Check first" : "Next step"}</h3>
          {lead && <p className="mt-1 text-sm font-medium text-t1">{lead.summary}</p>}
        </div>
        <button type="button" onClick={copy} className="inline-flex items-center gap-1.5 rounded-md border border-accent/30 px-2 py-1.5 font-medium text-accent hover:border-accent">
          <CopyIcon className="h-3.5 w-3.5" /> Copy brief for agent
        </button>
      </div>
      {(operation || site) && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          {evidence?.consumer && <span>{evidence.consumer} → {evidence.producer}</span>}
          {operation && <code className="select-all text-t1">{operation}</code>}
          {site && <code className="select-all">{evidence?.decode ? "Base decoder · " : evidence?.call ? "Base caller · " : evidence?.candidate_read ? "Possible read in updated client · " : ""}{site}</code>}
          {evidence?.candidate_read?.key && <span>Added field · <code className="select-all">{evidence.candidate_read.key.location}</code></span>}
          {evidence?.possible_read?.client_call && <span>Client call in base · <code className="select-all">{evidence.possible_read.client_call}</code></span>}
          {evidence?.possible_read && <span>Possible read in base · <code title={evidence.possible_read.location} className="select-all">
            {lineLabel(evidence.call ?? "", evidence.possible_read.location)}
          </code></span>}
          {evidence?.registration && evidence.registration !== site && <code className="select-all">Base registration · {evidence.registration}</code>}
        </div>
      )}
      <p className="max-w-prose text-t1">{brief.next_action}</p>
      {routesPending && (
        <p className="text-t2">HTTP routes are unchecked. Choose <strong>Check HTTP routes</strong> before copying to include missing registrations.</p>
      )}
      {manual && (
        <label className="block">
          Clipboard unavailable. Select and copy the review JSON.
          <textarea className="mt-2 w-full rounded border border-line bg-bg p-2 font-mono" readOnly
            onFocus={(event) => event.currentTarget.select()} value={JSON.stringify(brief)} />
        </label>
      )}
    </section>
  );
}
