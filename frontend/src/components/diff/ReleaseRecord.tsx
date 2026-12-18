import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, type ReceiptRef } from "@/lib/api";
import { explainEvidence, recordedDecision } from "@/lib/release";
import { extractErrorMessage, formatTimestamp } from "@/lib/utils";

export function ReleaseRecord({ review, proposal, publication }: {
  review: string;
  proposal?: ReceiptRef;
  publication?: ReceiptRef;
}) {
  const [open, setOpen] = useState(false);
  const [original, setOriginal] = useState(false);
  const receipt = original ? proposal : publication ?? proposal;
  if (!receipt) return null;
  return (
    <section aria-label="Release evidence" className="rounded-xl border border-line bg-bg-raised text-xs [overflow-wrap:anywhere]">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
        className="flex w-full flex-wrap items-center justify-between gap-2 px-5 py-4 text-left"
      >
        <span className="font-semibold text-t1">Release evidence</span>
        <span className="text-t2">{receipt === publication ? "Publication" : "Original proposal"} · {receipt.id.slice(0, 8)}</span>
        <span className="text-accent">{open ? "Hide details ↑" : "Inspect decision ↓"}</span>
      </button>
      {open && <div className="space-y-4 border-t border-line p-4 sm:px-5">
        {publication && proposal && <div className="flex flex-wrap gap-1">
          {["Publication", "Original proposal"].map((label, index) => (
            <button key={label} type="button" aria-pressed={original === Boolean(index)}
              onClick={() => setOriginal(Boolean(index))}
              className="rounded-md border border-line px-3 py-1.5 text-t2 aria-pressed:border-accent aria-pressed:text-accent">
              {label}
            </button>
          ))}
        </div>}
        <Decision key={receipt.id} receipt={receipt} review={review} published={receipt === publication} />
      </div>}
    </section>
  );
}

function Decision({ receipt, review, published }: { receipt: ReceiptRef; review: string; published: boolean }) {
  const [limit, setLimit] = useState(8);
  const [filter, setFilter] = useState("");
  const { data, error } = useQuery({
    queryKey: ["release", review, receipt.id, receipt.sha256, published],
    queryFn: async () => {
      const raw = await api.getReceipt(receipt.id);
      return { raw, doc: recordedDecision(raw, receipt, review, published) };
    },
    staleTime: Infinity,
    retry: false,
  });
  if (error) return <p role="alert" className="text-amber">{extractErrorMessage(error)}</p>;
  if (!data) return <p role="status">Loading recorded decision…</p>;
  const { doc, raw } = data;
  const e = doc.evidence;
  const rows = e.rows ?? [];
  const matches = rows.filter((r) => [r.consumer, r.operation, r.source, r.interface_name, r.call_site]
    .some((v) => v?.toLowerCase().includes(filter.trim().toLowerCase())));
  const blocking = doc.obligations.filter((o) => o.blocking);
  const approved = blocking.filter((o) => o.satisfied);
  const override = doc.decision === "overridden";
  function download() {
    const link = document.createElement("a");
    const url = URL.createObjectURL(new Blob([raw], { type: "application/json" }));
    link.href = url;
    link.download = "release-" + receipt.id + ".json";
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
  return <>
    <div className="flex flex-wrap items-start justify-between gap-3">
      <div className="space-y-1">
        <h3 className={override ? "font-medium text-amber" : "font-medium text-t1"}>
          {published
            ? (override ? "Override recorded" : "Published after approval") + " · " + approved.length + "/" + blocking.length + " required approvals"
            : "Proposal snapshot · See the review for subsequent responses"}
        </h3>
        <p className="text-t2">{formatTimestamp(doc.recorded_at)} · {e.dependencies} dependency records · {e.outside_scope} outside scope · {e.retired} retired</p>
      </div>
      <button type="button" className="rounded-md border border-line px-3 py-1.5 font-medium text-accent hover:border-accent" onClick={download}>
        Download receipt
      </button>
    </div>
    {published && blocking.length > 0 && <ul className="flex flex-wrap gap-2">
      {blocking.map((o) => <li key={o.consumer_id} className="min-w-0 rounded-md border border-line bg-bg px-2 py-1.5 text-t2 [overflow-wrap:anywhere]">
        <Link className="font-medium text-accent hover:underline" to={"/services/" + encodeURIComponent(o.consumer_id)}>{o.consumer}</Link>
        {" · "}{o.response ?? "No response"}
        {o.response && (o.authenticated_by ? " · key " + o.authenticated_by.key_id.slice(0, 8) : " · No verified key")}
        {o.attestations?.map(({ statement }) => (
          <details key={statement.verification_key} className="mt-1">
            <summary className="cursor-pointer text-accent">Signed check · {statement.report_sha256.slice(0, 12)}</summary>
            <dl className="mt-1 space-y-1">
              <dt>Report SHA-256</dt>
              <dd className="font-mono text-[11px] text-t1">{statement.report_sha256}</dd>
              <dt>Verification key</dt>
              <dd className="font-mono text-[11px] text-t1">{statement.verification_key}</dd>
            </dl>
            <p className="mt-2">Verify the download with the consumer’s public key and original report.</p>
          </details>
        ))}
      </li>)}
    </ul>}
    <div className="space-y-1 text-amber">
      {e.unknown_callers && <p>Caller coverage was unknown.</p>}
      {!!e.unreadable_baselines?.length && <p>Unreadable previous contracts · {e.unreadable_baselines.join(", ")}</p>}
      {!!doc.coverage_gaps?.length && <p>Unidentified traffic · {doc.coverage_gaps.join(", ")}</p>}
      {e.unmatched_observations > 0 && <p>{e.unmatched_observations} observed operations had no contract match.</p>}
      <p className="text-t3">{e.has_observed_traffic ? "Traffic counts may overlap across evidence sources." : "No observed traffic recorded. Actual usage remains unknown."}</p>
    </div>
    {rows.length > 0 ? <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-medium text-t1">Evidence · {matches.length} of {rows.length}</span>
        <input aria-label="Filter release evidence" type="search" value={filter} placeholder="Consumer, operation or source"
          className="w-full max-w-xs rounded-md border border-line bg-bg px-3 py-2 text-t1"
          onChange={(event) => { setFilter(event.currentTarget.value); setLimit(8); }} />
      </div>
      <ul className="divide-y divide-line">
        {matches.slice(0, limit).map((row, index) => {
          const { label, detail } = explainEvidence(row);
          return <li key={index} className="grid items-start gap-1 py-3 sm:grid-cols-[1fr_1fr_2fr] sm:gap-4">
            <div className="text-t1">{row.consumer || "Unidentified caller"} <span className="text-t3">· {row.source}</span></div>
            <div className="font-mono text-t2">{row.interface_name} {row.operation || "Unknown operation"}</div>
            <div className="space-y-1 text-t1">{label}{detail && <p className="text-t2">{detail}</p>}</div>
          </li>;
        })}
      </ul>
      {matches.length > limit && <button type="button" onClick={() => setLimit(limit + 8)} className="text-accent hover:underline">Show more evidence</button>}
    </div> : <p className="text-t2">No operation evidence recorded for this change.</p>}
    <p className="border-t border-line pt-3 font-mono text-[11px] text-t3">SHA-256 · {receipt.sha256}</p>
  </>;
}
