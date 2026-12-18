import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { cn, extractErrorMessage } from "@/lib/utils";
import { impactHandoff, lineLabel, parseLocation, referenceTrail, responseDifferences, traceOptions, tracePage, traceSearch, type ImpactHit, type ImpactQuery, type ImpactReport, type PathCheck, type ResponseRead } from "@/lib/impact";
import { CopyIcon } from "@/components/shared/Icons";
import { useToast } from "@/components/shared/Toast";
import { WatchButton } from "./OperationWatches";

const action = "rounded-lg border border-line-strong px-3 py-2 font-medium text-t1 hover:bg-bg-hover disabled:opacity-50";
const labels = {
  matched: "Route + spec", source_only: "Source route", spec_only: "Spec only", unknown: "Caller only",
  ambiguous: "Check ownership", invalid: "Invalid contract", conflict: "Conflicting declarations",
};
const eyebrow = "mb-2 text-2xs font-semibold uppercase tracking-widest text-t3";

function Coordinate({ file, children }: { file: string; children: string }) {
  const [params] = useSearchParams();
  if (!parseLocation(file)) return <code>{children}</code>;
  return <Link to={{ search: traceSearch(params, file) }} title={file}
    className="font-mono text-accent hover:underline">{children}</Link>;
}

function ReadEvidence({ read, site }: { read: ResponseRead; site: string }) {
  const origin = read.client_call ?? site;
  return (
    <div className="mt-2 space-y-1 border-l-2 border-accent/40 pl-3">
      {read.client_call && <p>Client call · <Coordinate file={read.client_call}>{lineLabel(site, read.client_call)}</Coordinate></p>}
      {read.body !== read.client_call && <p>{read.client_call ? "Result" : "Response body"} · <Coordinate file={read.body}>{lineLabel(origin, read.body)}</Coordinate></p>}
      <p>Possible read of <code className="font-semibold text-t1">{read.field}</code> ·{" "}
        <Coordinate file={read.location}>{lineLabel(origin, read.location)}</Coordinate>
      </p>
      {read.method && <p>Calls <code>{read.method}()</code>{read.optional_method ? " with optional chaining" : ""}.</p>}
      {read.destructured && <p>Destructures this key.</p>}
      {read.fallback && <p>Fallback for {read.fallback === "nullish" ? "null or undefined" : "undefined"}.</p>}
    </div>
  );
}

function PathChecks({ checks, file, omitted, input }: {
  checks: PathCheck[]; file: string; omitted?: number; input: ImpactQuery;
}) {
  return (
    <section className="mt-3 rounded-lg border border-line bg-bg p-3" aria-label="Path checks">
      <h3 className="font-semibold text-t1">Path checks · {checks.length + (omitted ?? 0)}</h3>
      <p className="mt-1 text-t2">A guard can reject a request. Follow the line numbers from the handler to each comparison.</p>
      <ul className="mt-2 divide-y divide-line">
        {checks.map(check => {
          const selected = input.file === file && input.line === check.line;
          return <li key={check.path + ":" + check.line}
            aria-current={selected ? "location" : undefined}
            className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 py-2 aria-[current=location]:bg-accent-dim">
            <Coordinate file={file + ":" + check.line}>{check.path}</Coordinate>
            <span className="flex flex-wrap items-center gap-1">
              <code>{check.function}</code>
              {check.via?.map((line, i) => <span key={i}>
                <Coordinate file={file + ":" + line}>{String(line)}</Coordinate> →{" "}
              </span>)}
              <Coordinate file={file + ":" + check.line}>{"L" + check.line}</Coordinate>
            </span>
          </li>;
        })}
      </ul>
      {!!omitted && <p>{omitted} more checks omitted. Search by path in tessera_context.</p>}
    </section>
  );
}

function Evidence({ hit, input }: { hit: ImpactHit; input: ImpactQuery }) {
  const problem = ["conflict", "invalid", "ambiguous"].includes(hit.contract_state);
  const registration = hit.registrations?.[0]?.location;
  const write = hit.handler_write;
  const hints = hit.registrations?.flatMap(reg => reg.path_checks?.filter(c => c.possible_requests?.length) ?? []) ?? [];
  return (
    <article className={cn("rounded-xl border bg-bg-raised", problem ? "border-amber/50" : "border-line-strong")}>
      <header className="flex flex-wrap items-center justify-between gap-3 border-b border-line p-4">
        <div className="min-w-0 space-y-2">
          <p className="flex flex-wrap items-center gap-2">
            <span className={cn("rounded-md px-2 py-1 text-2xs font-semibold", problem ? "bg-amber-dim text-amber" : "bg-accent-dim text-accent")}>
              {labels[hit.contract_state]}
            </span>
            <span className="font-medium">{hit.service}</span>
          </p>
          <h2 className="select-all font-mono text-sm font-semibold text-t1 sm:text-base">{hit.operation}</h2>
        </div>
        {hit.watch_arguments && <WatchButton target={{ ...hit.watch_arguments, registration_file: registration?.replace(/:\d+$/, "") }} />}
      </header>
      {write && (
        <section aria-label="Response field check" className={cn("space-y-1 border-b border-line p-4",
          write.named_in_success_response ? "bg-bg" : "bg-amber-dim")}>
          <h3 className={cn("font-semibold", write.named_in_success_response ? "text-t1" : "text-amber")}>
            <code className="select-all">{write.key}</code>
            {write.named_in_success_response ? " is named in a success response" : " is missing from the documented response fields"}
          </h3>
          <p>Line {write.line} assigns this key. Check whether the handler returns it.</p>
          {!write.named_in_success_response && <p>{write.allows_additional_properties
            ? "The schema allows extra keys. Removing this one could affect clients without changing the spec."
            : "The schema forbids extra keys. Check the actual response against the contract."}</p>}
        </section>
      )}
      <div className="grid gap-5 p-4 lg:grid-cols-2">
        <div className="min-w-0 space-y-4">
          {!!hit.registrations?.length && <div>
            <h3 className={eyebrow}>Implementation</h3>
            {hit.registrations.map(({ location, handler, path_checks, omitted_checks }) => <div key={location} className="space-y-1">
              {handler && <><code className="font-semibold text-t1">{handler.name}</code>
                <p><code>{handler.file}:{handler.start}–{handler.end}</code></p></>}
              <p>Registered at <Coordinate file={location}>{location}</Coordinate></p>
              {handler && !!path_checks?.length &&
                <PathChecks file={handler.file} checks={path_checks} omitted={omitted_checks} input={input} />}
            </div>)}
          </div>}
          {!!hit.response_keys?.length && <div>
            <h3 className={eyebrow}>Go response keys</h3>
            {hit.response_keys.map(key => <div key={key.location + key.field} className="mb-2 space-y-1">
              <p>{key.optional ? "Optional " : key.declared ? "Declared " : ""}<code className="font-semibold text-t1">{key.field}</code>{key.json_type && ` (${key.json_type})`} · <Coordinate file={key.location}>{key.location}</Coordinate></p>
              {key.writer && <p>Writer call · <Coordinate file={key.writer}>{key.writer}</Coordinate></p>}
              <p>Encoded at <code>{key.encode}</code></p>
            </div>)}
            {!!hit.omitted_response_keys && <p>{hit.omitted_response_keys} more keys omitted.</p>}
          </div>}
          {hit.contracts?.map(spec => {
            const { path, declarations, definition, valid, document_issue: issue } = spec;
            const trail = referenceTrail(spec, input);
            const differences = responseDifferences(declarations ?? []);
            return <div key={path}>
              <h3 className={eyebrow}>Contract{!valid && <span className="text-amber"> · failed validation</span>}</h3>
              {definition ? <Coordinate file={path + ":" + definition.start}>
                {path + ":" + definition.start + (definition.end !== definition.start ? "–" + definition.end : "")}
              </Coordinate> : <code className="text-t1">{path}</code>}
              {trail.length > 0 && <div className="mt-2 flex flex-wrap items-center gap-1" role="group" aria-label="Component references">
                <span>Follow $ref</span>
                {trail.map((location, i) => (
                  <span key={i}>→ <Coordinate file={location}>{lineLabel(i ? trail[i-1] : path, location)}</Coordinate></span>
                ))}
              </div>}
              {issue && <div className="mt-2 rounded-lg bg-amber-dim p-2">
                <p className="font-medium text-amber">Document issue · {issue.kind === "duplicate_key" ? "Duplicate key" :
                  issue.kind === "sibling_component" ? "Unresolved file reference" : "Unresolved schema"}</p>
                <div className="flex flex-wrap gap-x-2">
                  {issue.lines.map((line, i) => <Coordinate key={i} file={path + ":" + line}>{"Line " + line}</Coordinate>)}
                  {!!issue.omitted && <span>and {issue.omitted} more</span>}
                </div>
                <p>This can affect validation even when the issue is in another operation.</p>
              </div>}
              {declarations?.map((site, i) => (
                <div key={i} className="mt-2 flex flex-wrap items-center gap-1">
                  <span className="mr-2">
                    <Coordinate file={path + ":" + (site.method_line ?? site.path_line)}>
                      {site.method_line ? "Method " + site.method_line : "Path " + site.path_line}
                    </Coordinate>
                    {site.method_line && site.method_line !== site.path_line ? " · Path " + site.path_line : ""}
                  </span>
                  {!site.method_line ? <span className="text-amber">Method absent</span> :
                    site.responses?.map(code => <code key={code} className={cn("rounded px-1.5 py-0.5", differences.includes(code) ? "bg-amber-dim font-bold text-amber" : "bg-bg text-t2")}>{code}</code>)}
                </div>
              ))}
              {differences.length > 0 && <p className="mt-2 font-medium text-amber">Only some declarations list {differences.join(", ")}.</p>}
            </div>;
          })}
        </div>
        <div className="min-w-0">
          <h3 className={eyebrow}>Possible callers</h3>
          {hints.length > 0 && <section className="mb-4" aria-label="Possible requests">
            <p>These requests match the method and path. Check the configured base URL to confirm the destination.</p>
            <ul className="mt-2 divide-y divide-line">
              {hints.map((c, i) => <li className="space-y-1 py-2" key={i}>
                <code className="font-semibold text-t1">{c.path}</code>
                {c.possible_requests?.map(({ request, invocation }, j) => <p key={j}>
                  {invocation && <><Coordinate file={invocation}>{invocation}</Coordinate> →{" "}</>}
                  <Coordinate file={request}>{request}</Coordinate>
                </p>)}
                {!!c.omitted_requests && <p>{c.omitted_requests} more possible requests omitted.</p>}
              </li>)}
            </ul>
          </section>}
          {!hit.call_sites.length && !hints.length && <p>No direct caller found. Check other repositories and live traffic.</p>}
          <ul className="divide-y divide-line">
            {hit.call_sites.map(site => <li className="py-2 first:pt-0" key={JSON.stringify(site)}>
              <p className="font-semibold text-t1">{site.consumer}</p><Coordinate file={site.location}>{site.location}</Coordinate>
              {!!site.client_calls?.length && <div className="mt-2 space-y-1 border-l-2 border-accent/40 pl-3">
                <p>Imported client calls</p>
                {site.client_calls.map(file => <p key={file}><Coordinate file={file}>{lineLabel(site.location, file)}</Coordinate></p>)}
                {!!site.omitted_client_calls && <p>{site.omitted_client_calls} more calls omitted.</p>}
                <p className="text-t3">Field usage at these calls is unknown.</p>
              </div>}
              {site.possible_read && <ReadEvidence site={site.location} read={site.possible_read} />}
              {!!site.additional_reads?.length && <details className="mt-2">
                <summary className="cursor-pointer text-accent">More possible reads ({site.additional_reads.length})</summary>
                {site.additional_reads.map((read, i) => <ReadEvidence key={i} site={site.location} read={read} />)}
                {!!site.omitted_reads && <p className="mt-2">{site.omitted_reads} more reads omitted.</p>}
              </details>}
            </li>)}
          </ul>
          {!!hit.omitted_sites && <p className="mt-2 text-t3">{hit.omitted_sites} additional {hit.omitted_sites === 1 ? "location" : "locations"} omitted.</p>}
        </div>
      </div>
    </article>
  );
}

function Handoff({ input, report }: { input: ImpactQuery; report: ImpactReport }) {
  const [manual, setManual] = useState(false);
  const toast = useToast();
  async function copy() {
    try {
      await navigator.clipboard.writeText(impactHandoff(input, report));
      setManual(false);
      toast.success("Impact copied", "Includes the MCP request and evidence on this page.");
    } catch {
      setManual(true);
    }
  }
  return <>
    <button onClick={copy} className="inline-flex items-center gap-1.5 py-1.5 font-medium text-accent hover:underline">
      <CopyIcon className="h-3.5 w-3.5" /> Copy for agent
    </button>
      {manual && <label className="w-full">Clipboard unavailable. Select and copy the request and evidence on this page.
        <textarea autoFocus rows={6} className="w-full bg-bg p-2 font-mono" aria-label="Agent evidence" readOnly value={impactHandoff(input, report)} onFocus={e => e.target.select()} />
      </label>}
  </>;
}

function TraceResults({ input, session }: { input: ImpactQuery; session: string }) {
  const [offset, setOffset] = useState(0);
  const page = offset ? { ...input, offset } : input;
  const result = useQuery({
    queryKey: ["explore", "impact", session, page],
    queryFn: ({ signal }) => api.exploreImpact(page, signal, session),
    ...traceOptions,
  });
  if (!result.isFetchedAfterMount || result.isFetching) return <p role="status">Tracing the selected source…</p>;
  if (result.isError || !result.data) return <div role="alert" className="space-y-2">
    <p className="text-amber">{extractErrorMessage(result.error)}</p>
    <button className={action} onClick={() => void result.refetch()}>Retry trace</button>
  </div>;
  const report = result.data;
  const range = tracePage(report, offset);
  if (!range) return <div className="space-y-2">
    <p role="status">The results changed. This page is now empty.</p>
    <button className={action} onClick={() => setOffset(0)}>Return to first page</button>
  </div>;
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p role="status">{input.line && <>Line {input.line} · </>}{report.total_matches} {report.total_matches === 1 ? "operation" : "operations"} · Static evidence · {report.commit ? <code>{report.commit.slice(0, 12)}</code> : report.scope === "workspace" ? "Workspace files" : "Working tree"}</p>
        <Handoff key={offset} input={page} report={report} />
      </div>
      {(offset > 0 || !!range.next) && <div className="flex flex-wrap items-center gap-3">
        <button className={action} disabled={!offset} onClick={() => setOffset(range.previous)}>Previous</button>
        <span role="status">{range.start}–{range.end} of {report.total_matches}</span>
        <button className={action} disabled={!range.next} onClick={() => setOffset(range.next ?? 0)}>Next</button>
      </div>}
      {report.status === "unresolved" && report.dynamic_path && (
        <section aria-label="Candidate routes" className="space-y-2 rounded-lg border border-amber/30 bg-amber-dim p-4 [overflow-wrap:anywhere]">
          <h3 className="font-semibold text-amber">Check path segment {report.dynamic_path.segment}</h3>
          <p>{report.dynamic_path.consumer} builds the URL at <Coordinate file={report.dynamic_path.call}>{report.dynamic_path.call}</Coordinate>.
            {" "}These {report.dynamic_path.service} routes fit the pattern. Check which one receives the request.</p>
          <ul className="divide-y divide-line">
            {report.dynamic_path.candidates.map(candidate => (
              <li className="flex flex-wrap justify-between gap-2 py-1" key={candidate.route}>
                <code>{candidate.route}</code>
                <Coordinate file={candidate.registration}>{candidate.registration}</Coordinate>
              </li>
            ))}
          </ul>
        </section>
      )}
      {report.results.map(hit => <Evidence key={JSON.stringify([hit.service, hit.operation])} hit={hit} input={input} />)}
      <p className="font-medium text-t1">{report.status === "located" && !report.results.some(hit => hit.handler_write && !hit.handler_write.named_in_success_response)
        ? "Check the listed callers against the proposed change. A call alone cannot prove which fields the client needs."
        : report.next_action}</p>
      <ul>{report.unknowns.map(note => <li key={note}>{note}</li>)}</ul>
    </div>
  );
}

export function TraceCode({ session, location, example, onTrace, workspace }: {
  session: string; workspace: boolean; location: string; example?: string; onTrace: (value: string) => void;
}) {
  const [text, setText] = useState(location);
  const [revision, setRevision] = useState(0);
  const input = parseLocation(text);
  return (
    <section aria-label="Trace code" className="space-y-3">
      <form className="flex flex-wrap items-end gap-2" onSubmit={e => {
        e.preventDefault();
        if (!input) return;
        onTrace(text.trim());
        setRevision(n => n + 1);
      }}>
        <label className="min-w-0 grow basis-64 space-y-2">
          <span className="font-semibold text-t1">Project file or file:line</span>
          <input className="block w-full rounded-lg border border-line-strong bg-bg-raised px-3 py-2 font-mono text-base text-t1 sm:text-sm"
            required autoComplete="off" autoCapitalize="none" spellCheck={false} placeholder={example ?? "services/catalog/routes.go:42"}
            value={text} onChange={e => setText(e.target.value)} />
        </label>
        <button disabled={!input} className="rounded-lg bg-accent px-4 py-2 font-semibold text-bg hover:opacity-90 disabled:opacity-50">Trace impact</button>
      </form>
      {workspace && <p>Keep the folder prefix shown on the map. A standalone file like <code>catalog.yaml</code> appears as <code>catalog/catalog.yaml</code>.</p>}
      {text && !input && <p role="alert" className="text-amber">Enter a project-relative path and an optional positive line number.</p>}
      {input && text.trim() === location ? <TraceResults key={revision} input={input} session={session} /> :
        <div className="space-y-2">
          <p>Find operations from a caller, registration, handler, Rust path check, or an OpenAPI, Protobuf or GraphQL operation. Omit the line to scan the file.</p>
          {example && <button className="text-left text-accent hover:underline" onClick={() => { setText(example); onTrace(example); }}>Try <code>{example}</code> →</button>}
        </div>}
    </section>
  );
}
