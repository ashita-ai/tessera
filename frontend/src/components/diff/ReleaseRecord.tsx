import { useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, ApiError, type ReceiptRef } from "@/lib/api";
import { checkStatus, compareArtifacts, compareConsumerCommits, contractDecision, explainEvidence, explainHold, recordedDecision, testedArtifacts, testedCommits, type RecordedCheck, type RecordedDecision } from "@/lib/release";
import { extractErrorMessage, formatTimestamp } from "@/lib/utils";

function count(n: number, label: string) {
  return n.toLocaleString() + " " + label + (n === 1 ? "" : "s");
}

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

export function ContractRelease({ contract }: { contract: string }) {
  const [open, setOpen] = useState(false);
  const { data, error } = useQuery({
    queryKey: ["contract-receipt", contract],
    enabled: open,
    queryFn: async () => {
      const raw = await api.getContractReceipt(contract);
      return { raw, ...contractDecision(raw, contract) };
    },
    retry: false,
    staleTime: Infinity,
  });
  return <section aria-label="Release evidence" className="rounded-lg border border-line bg-bg p-3 text-xs [overflow-wrap:anywhere]">
    <button type="button" className="flex w-full flex-wrap justify-between gap-2 text-left text-t1" aria-expanded={open}
      onClick={() => setOpen(!open)}>
      <span className="font-medium">Release evidence</span>
      <span className="text-accent">{open ? "Hide details ↑" : "Inspect decision ↓"}</span>
    </button>
    {open && <div className="mt-3 space-y-3 border-t border-line pt-3">
      {error instanceof ApiError && error.status === 404 ? <p className="text-t2">No stored receipt for this revision. The original decision is unknown.</p>
        : error ? <p role="alert" className="text-amber">{extractErrorMessage(error)}</p>
        : data ? <Evidence {...data} contract={contract} /> : <p role="status">Loading recorded decision…</p>}
    </div>}
  </section>;
}

function CurrentStatus({ doc, receipt, contract }: { doc: RecordedDecision; receipt: ReceiptRef; contract: string }) {
  const [limit, setLimit] = useState(5);
  const check = useMutation({
    mutationFn: async () => checkStatus(await api.getReleaseStatus(contract), contract, receipt, doc),
    retry: false,
  });
  const status = check.data;
  return <div className="space-y-2 rounded-lg border border-line p-3">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <span className="font-medium text-t1">Current registry · {doc.environment}</span>
      <button type="button" disabled={check.isPending} className="rounded-md border border-line px-3 py-1.5 font-medium text-accent hover:border-accent"
        onClick={() => { setLimit(5); check.mutate(); }}>
        {check.isPending ? "Checking…" : status ? "Check again" : "Check current status"}
      </button>
    </div>
    {check.error ? <p role="alert" className="text-amber">
      {check.error instanceof ApiError && check.error.status === 404
        ? "Current status unavailable. Check the server version and contract ID before rollout."
        : extractErrorMessage(check.error)}
    </p>
      : status ? <div role="status" className="space-y-2 text-t2">
        <p className={status.current ? "text-t1" : "text-amber"}>
          {status.current ? "No holds found" : "Hold deployment"} · {formatTimestamp(status.checked_at)}
        </p>
        <p>{status.reassessed
          ? count(status.interfaces, "interface") + " checked · " + count(status.required, "required consumer") + "."
          : "Consumer impact was not reassessed."} This snapshot cannot confirm what is running.</p>
        {status.holds.length > 0 && <ul className="divide-y divide-line">
          {status.holds.slice(0, limit).map((h, i) => {
            const iface = doc.interfaces.find((v) => v.id === h.interface_id);
            return <li key={i} className="space-y-1 py-2">
              <p className="font-medium text-t1">{explainHold(h.code)}</p>
              {h.consumer_id && <Link className="text-accent hover:underline" to={"/services/" + encodeURIComponent(h.consumer_id)}>{h.consumer || h.consumer_id}</Link>}
              <p className="font-mono text-[11px]">{[iface?.name, h.operation, h.field, h.source, h.call_site].filter(Boolean).join(" · ")}</p>
              {h.active_contract_id && <p>Active contract · {h.active_contract_id}</p>}
            </li>;
          })}
        </ul>}
        {status.holds.length > limit && <button type="button" className="text-accent" onClick={() => setLimit(limit + 5)}>More holds ({status.holds.length - limit})</button>}
      </div> : <p className="text-t2">Recheck every contract in this publication against current callers and review requirements.</p>}
  </div>;
}

function Decision({ receipt, review, published }: { receipt: ReceiptRef; review: string; published: boolean }) {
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
  return <Evidence {...data} receipt={receipt} contract={data.doc.interfaces?.[0]?.contract_id} />;
}

function CompareArtifacts({ checks }: { checks: RecordedCheck[] }) {
  const [input, setInput] = useState("");
  const result = compareArtifacts(checks, input);
  return <details>
    <summary className="cursor-pointer text-accent">Compare producer artifacts</summary>
    <label className="mt-2 block">
      Paste the deployment outputs as name=sha256:digest, one per line
      <textarea value={input} onChange={e => setInput(e.currentTarget.value)}
        className="mt-1 block w-full rounded-md border border-line bg-bg-raised p-2 font-mono text-t1"
        autoComplete="off" spellCheck={false} autoCapitalize="off" rows={3} />
    </label>
    <div className="mt-2" role="status">
      {!result ? "This comparison stays in your browser." : result.invalid
        ? <p className="text-amber">Enter up to 16 distinct lowercase names with full SHA-256 digests.</p>
        : result.matched === result.total
          ? <p className="text-t1">Every signed check lists this exact set of outputs.</p>
          : <p className="text-amber">
              {result.total === 1 ? "The signed check differs." : `${result.matched} of ${result.total} checks list this exact set.`}{" "}
              Check <span className="font-mono">{result.differences.join(", ")}</span> before rollout.
            </p>}
    </div>
  </details>;
}

function ConsumerChecks({ checks, consumer }: { checks: RecordedCheck[]; consumer: string }) {
  const [input, setInput] = useState("");
  const result = compareConsumerCommits(checks, input);
  const canCompare = checks.every(check => testedCommits(check).length > 0);
  return <div className="mt-2 space-y-2">
    {checks.map(check => {
      const { statement } = check;
      const commits = testedCommits(check);
      const artifacts = testedArtifacts(check);
      return <details key={statement.verification_key}>
        <summary className="cursor-pointer text-accent">Signed check · {statement.report_sha256.slice(0, 12)}</summary>
        <dl className="mt-2 space-y-1">
          <dt>Consumer commits reported by the signer</dt>
          <dd className="space-y-1 font-mono text-[11px] text-t1">
            {commits.length ? commits.map(sha => <p key={sha}>{sha}</p>) : "Unknown"}
          </dd>
          {artifacts.length > 0 && <>
            <dt>Producer artifacts reported by the signer</dt>
            <dd className="space-y-1 break-all font-mono text-[11px] text-t1">
              {artifacts.map(pin => <p key={pin}>{pin}</p>)}
            </dd>
          </>}
          <dt>Report SHA-256</dt>
          <dd className="font-mono text-[11px] text-t1">{statement.report_sha256}</dd>
          <dt>Verification key</dt>
          <dd className="font-mono text-[11px] text-t1">{statement.verification_key}</dd>
        </dl>
      </details>;
    })}
    {checks.some(check => testedArtifacts(check).length > 0) && <CompareArtifacts checks={checks} />}
    {canCompare ? <details>
      <summary className="cursor-pointer text-accent">Compare deployed commits</summary>
      <label className="mt-2 block">
        Current {consumer} commits, one per line
        <textarea value={input} onChange={event => setInput(event.currentTarget.value)}
          className="mt-1 block w-full rounded-md border border-line bg-bg-raised p-2 font-mono text-t1"
          autoComplete="off" spellCheck={false} autoCapitalize="off" rows={3} />
      </label>
      <div className="mt-2" role="status">
        {!result ? "This comparison stays in your browser." : result.invalid
          ? <p className="text-amber">Use full lowercase Git hashes.</p>
          : result.missing.length
            ? <div className="text-amber">Missing from at least one signed check
              {result.missing.map(sha => <p key={sha} className="font-mono">{sha}</p>)}
            </div>
            : <p className="text-t1">Every signed check lists {count(result.total, "entered commit")}.</p>}
      </div>
    </details> : <p className="text-amber">Consumer revisions unknown for one or more checks.</p>}
    <p>Verify the receipt with the consumer’s trusted public key and original report before rollout.</p>
  </div>;
}

function Evidence({ doc, raw, receipt, contract }: { doc: RecordedDecision; raw: string; receipt: ReceiptRef; contract?: string }) {
  const [limit, setLimit] = useState(8);
  const [filter, setFilter] = useState("");
  const published = doc.phase === "published";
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
          {doc.decision === "automatic" ? "Published automatically" : published
            ? (override ? "Override recorded" : doc.finalization_token ? "Producer confirmed publication" : "Published after approval") + " · " + approved.length + "/" + blocking.length + " required approvals"
            : "Proposal snapshot · See the review for subsequent responses"}
        </h3>
        {doc.finalization_token && <p className="text-t2">{doc.authenticated_by
          ? "Producer key " + doc.authenticated_by.key_id.slice(0, 8)
          : "No verified producer key"} · Review {doc.finalization_token.slice(0, 12)}</p>}
        <p className="text-t2">{formatTimestamp(doc.recorded_at)} · {count(e.dependencies, "dependency record")} · {e.outside_scope} outside scope · {e.retired} retired</p>
      </div>
      <button type="button" className="rounded-md border border-line px-3 py-1.5 font-medium text-accent hover:border-accent" onClick={download}>
        Download receipt
      </button>
    </div>
    {published && contract && <CurrentStatus contract={contract} receipt={receipt} doc={doc} />}
    {published && blocking.length > 0 && <ul className="flex flex-wrap gap-2">
      {blocking.map((o) => <li key={o.consumer_id} className="min-w-0 rounded-md border border-line bg-bg px-2 py-1.5 text-t2 [overflow-wrap:anywhere]">
        <Link className="font-medium text-accent hover:underline" to={"/services/" + encodeURIComponent(o.consumer_id)}>{o.consumer}</Link>
        {" · "}{o.response ?? "No response"}
        {o.response && (o.authenticated_by ? " · key " + o.authenticated_by.key_id.slice(0, 8) : " · No verified key")}
        {!!o.attestations?.length && <ConsumerChecks checks={o.attestations} consumer={o.consumer} />}
      </li>)}
    </ul>}
    <div className="space-y-1 text-amber">
      {e.unknown_callers && <p>Caller coverage was unknown.</p>}
      {!!e.unreadable_baselines?.length && <p>Unreadable previous contracts · {e.unreadable_baselines.join(", ")}</p>}
      {!!doc.coverage_gaps?.length && <p>Unidentified traffic · {doc.coverage_gaps.join(", ")}</p>}
      {e.unmatched_observations > 0 && <p>{e.unmatched_observations} observed operations had no contract match.</p>}
      <p className="text-t3">{e.has_observed_traffic ? "Traffic counts may overlap across evidence sources." : "No traffic recorded at the time of this decision. Actual usage was unknown."}</p>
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
