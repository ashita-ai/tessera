import { useId, useMemo, useRef, useState, type ReactNode } from "react";
import { DiffChangeList } from "@/components/diff/DiffViewer";
import { ProtocolBadge } from "@/components/shared/Badges";
import { RefreshIcon } from "@/components/shared/Icons";
import { type ServiceGraph, type ExploreReview, type ExploreReviewCaller, type ExploreReviewFile, type ExploreReviewRoute } from "@/lib/api";
import { freezeHeading, filesWithBreakingRule, filterReviewChanges, filterReviewFiles, filterReviewRoutes, reviewChanges, reviewSummary, routeAdvisory, routeResult, type ReviewRow } from "@/lib/exploreReview";
import { cn } from "@/lib/utils";
import { pageSize, ReviewList, ReviewPage } from "./ExploreReviewList";
import { ReviewFocus } from "./ReviewFocus";
import { ReviewWire } from "./ExploreReviewWire";
import type { ReviewState } from "./ExploreReviewAction";

interface ComparisonProps {
  state: ReviewState;
  base: string;
  head?: string;
  graph?: ServiceGraph;
  check: (routes: boolean) => Promise<void>;
  historyAction: ReactNode;
}

export function Comparison({ state, base, head, graph, check, historyAction }: ComparisonProps) {
  const again = useRef<HTMLButtonElement>(null);
  const report = state.status === "done" ? state.data : undefined;
  const summary = useMemo(() => report && reviewSummary(report), [report]);
  const checking = state.routes ? "Checking changes and HTTP routes…" : "Checking changes…";
  const sharedFailure = state.routes && !!summary?.callerError && summary.callerError === report?.route_scan?.error;
  const shared = report?.shared_component_gaps;
  const routeOnly = state.routes && report && !shared?.length && !summary?.rows.length ? routeAdvisory(routeResult(report).scan) : undefined;
  const contractRisk = !!(summary?.breaking || summary?.invalid);
  const freeze = report?.brief?.freeze;
  const wireFirst = !!summary?.wire?.advisory && !shared?.length && !contractRisk && !routeOnly && !freeze;
  const blocked = contractRisk || report?.brief?.gate === "fail";
  const advisory = shared?.length || routeOnly || wireFirst || report?.brief?.status === "needs_review";
  const heading = state.status === "pending" ? checking :
    freeze ? freezeHeading(report) :
    routeOnly ?? summary?.headline ?? "Review unavailable";

  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div role="status" className="min-w-0">
          <h3 className={cn("text-sm font-semibold", blocked ? "text-red" : advisory ? "text-amber" : "text-t1")}>
            {heading}
          </h3>
          <p>
            {!!summary?.rows.length && `${summary.rows.length} contract ${summary.rows.length === 1 ? "file" : "files"} · `}
            {!!routeOnly && <>No tracked contract changes · </>}
            {head ? "Pinned Git comparison" :
              <>Git base <code className="text-t1" title={report?.base_commit}>{report?.base_commit?.slice(0, 12) || base}</code></>}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-3">
          {state.status !== "pending" && historyAction}
          {report && !state.routes && (
            <button type="button" className="py-2 font-medium text-accent hover:underline"
              onClick={() => {
                again.current?.focus();
                void check(true);
              }}>
              Check HTTP routes
            </button>
          )}
          <button ref={again} type="button" onClick={() => check(state.routes)} aria-disabled={state.status === "pending"}
            className="inline-flex items-center gap-1.5 rounded-md border border-line-strong bg-bg px-3 py-2 font-medium text-accent hover:bg-bg-hover aria-disabled:opacity-50">
            <RefreshIcon className="h-3.5 w-3.5" /> Check again
          </button>
        </div>
      </div>
      {state.status === "failed" && <p role="alert" className="rounded-md bg-amber-dim p-3 text-amber">{state.message}</p>}
      {report?.brief?.freeze && (
        <div className="space-y-2">
          {report.brief.gate_reason && <p className="font-medium text-t1">{report.brief.gate_reason}</p>}
          {!report.files.length && !shared?.length && !routeOnly && <p>No tracked API specification changed. The catalog may include inferred drafts.</p>}
          <p>Route checks look for missing handlers. They cannot verify behavior such as pagination or field use.</p>
          <details>
            <summary className="cursor-pointer font-medium text-accent">Use this baseline in CI</summary>
            <p className="my-1">Run from the same project directory with both commits available. This compares the checked-out commit with the frozen base.</p>
            <code className="block select-all rounded bg-bg p-2 text-t1">tessera review --freeze --base {report.base_commit} --head HEAD -f brief</code>
          </details>
        </div>
      )}
      {report?.brief && <ReviewFocus brief={report.brief} />}
      {!!shared?.length && <section className="space-y-2 rounded-lg bg-amber-dim p-3 [overflow-wrap:anywhere]" aria-label="Shared OpenAPI files">
        <h3 className="font-semibold text-amber">Shared OpenAPI files</h3>
        <p>These files changed outside the referring contracts. Bundle each revision separately before comparing.</p>
        {shared.map(gap => <p key={gap.path}>
          <code className="select-all">{gap.path}</code> · {gap.referring_contracts} unchanged {gap.referring_contracts === 1 ? "contract" : "contracts"}
          {" · "}<code className="select-all">{gap.example_reference}</code>
        </p>)}
      </section>}
      {summary?.wire && <ReviewWire graph={graph} wire={summary.wire} lead={wireFirst} head={head} />}
      {report && state.routes && <ReviewRoutes report={report} sharedFailure={sharedFailure} />}
      {summary?.callerError && !sharedFailure && (
        <p role="alert" className="rounded-md bg-amber-dim p-3 text-amber">
          Caller scan unavailable. {summary.callerError} Verify affected callers before shipping.
        </p>
      )}
      {summary && report && (summary.rows.length ? (
        <ReviewFiles rows={summary.rows} report={report} callerError={!!summary.callerError} />
      ) : !shared?.length && !state.routes && !report.brief && (
        <p>Changed a handler without editing its contract? Choose <strong>Check HTTP routes</strong> to find missing registrations and changed Go response keys.</p>
      ))}
    </>
  );
}

interface ReviewFilesProps {
  rows: ReviewRow[];
  report: ExploreReview;
  callerError: boolean;
}

function ReviewFiles({ rows, report, callerError }: ReviewFilesProps) {
  const [selected, setSelected] = useState("");
  const rules = report.brief?.breaking_rules ?? [];
  const rule = rules.some(item => item.rule === selected) ? selected : "";
  const files = filesWithBreakingRule(rows, rule);
  return (
    <>
      {rules.length > 0 && (
        <section aria-label="Breaking changes by rule" className="space-y-2">
          <h3 className="font-semibold text-t1">Breaking changes by rule</h3>
          <div className="flex flex-wrap gap-2">
            {rules.map(item => (
              <button key={item.rule} type="button" aria-pressed={rule === item.rule}
                title={item.rule} onClick={() => setSelected(rule === item.rule ? "" : item.rule)}
                className="rounded-md border border-line-strong bg-bg px-2 py-1.5 text-left text-t1 hover:border-accent aria-pressed:border-accent aria-pressed:bg-accent-dim">
                <span className="inline-block first-letter:uppercase">{item.rule.toLowerCase().replaceAll("_", " ")}</span>{" "}
                <span className="ml-1 rounded bg-bg-raised px-1.5 py-0.5 font-semibold tabular-nums text-accent">{item.count}</span>
              </button>
            ))}
          </div>
          {!!report.brief?.other_breaking_rules && <p>Showing the five most frequent rules. Search a file for other changes.</p>}
          {rule && <p role="status">{files.length !== rows.length && <>Showing {files.length} of {rows.length} files. </>}Totals and callers cover each full file.{" "}
            <button type="button" className="font-medium text-accent hover:underline" onClick={() => setSelected("")}>Show all changes</button>
          </p>}
        </section>
      )}
      <ReviewList key={rule} rows={files} label="files" placeholder="Search files or callers" filter={filterReviewFiles}
        showSearch={files.some(({ file }) => (file.callers?.length ?? 0) > pageSize)}>
        {(visible) => <FileSelection rows={visible} report={report} callerError={callerError} rule={rule} />}
      </ReviewList>
    </>
  );
}

function FileSelection({ rows, report, callerError, rule }: ReviewFilesProps & { rule: string }) {
  const [index, setIndex] = useState(0);
  const selected = rows[index] ?? rows[0];
  const details = useRef<HTMLHeadingElement>(null);
  const id = useId();
  const { file, kind } = selected;
  const all = file.diff?.changes ?? [];
  const changes = reviewChanges(rule ? all.filter(c => c.severity === "breaking" && c.code === rule) : all);
  const callers = kind === "breaking" && !callerError && <SourceCallers file={file} report={report} />;
  return (
    <>
      {report.files.length > 1 && (
        <div className="rounded-lg border border-line bg-bg">
          <table aria-label="Contract files" className="w-full table-fixed text-left">
            <thead className="text-[11px]">
              <tr>
                <th className="px-3 py-1.5 font-medium">Contract file</th>
                <th className="w-24 px-2 py-1.5 font-medium sm:w-32">Result</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row, i) => (
                <tr key={row.file.path} className={cn("border-t border-line", row === selected && "bg-accent-dim")}>
                  <th scope="row" className="font-normal">
                    <button type="button" aria-pressed={row === selected} aria-controls={id}
                      onClick={() => {
                        setIndex(i);
                        requestAnimationFrame(() => details.current?.focus());
                      }}
                      className={cn("block w-full px-3 py-2 text-left font-mono text-[11px] hover:underline",
                        row === selected ? "border-l-2 border-accent text-accent" : "text-t1")}>
                      {row.file.path}
                    </button>
                  </th>
                  <td className="px-2 py-1 text-[11px]">
                    {row.kind === "invalid" ? <span className="text-red">Invalid</span>
                      : row.kind === "breaking" ? <span className="text-red">{row.file.diff?.breaking_count || 1} breaking</span>
                      : row.kind === "warning" ? <span className="text-amber">{row.file.diff?.warning_count} {row.file.diff?.warning_count === 1 ? "warning" : "warnings"}</span>
                      : "No breaks"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <section key={file.path} id={id} className="space-y-2">
        <h3 ref={details} tabIndex={report.files.length > 1 ? 0 : undefined} className="flex flex-wrap items-center gap-2 text-t1">
          {file.diff?.protocol && <ProtocolBadge protocol={file.diff.protocol} />}
          <code className="min-w-0 font-semibold">{file.path}</code>
        </h3>
        {kind === "invalid" || !file.diff ? (
          <InvalidContract file={file} pinned={!!report.head_commit} />
        ) : (
          <>
            {rule ? <p>{changes.length} of {all.length} changes in this file match the selected rule.</p>
              : changes.length !== 1 && file.diff.summary && <p>{file.diff.summary}</p>}
            {changes.length > 1 && callers}
            {changes.length ? (
              <ReviewList rows={changes} label="changes" placeholder="Search operation, field or rule" filter={filterReviewChanges}>
                {(visible) => <DiffChangeList changes={visible} />}
              </ReviewList>
            ) : <DiffChangeList changes={changes} />}
            {changes.length <= 1 && callers}
          </>
        )}
      </section>
    </>
  );
}

function InvalidContract({ file, pinned }: { file: ExploreReviewFile; pinned: boolean }) {
  const { unresolved_reference: ref, partial_review: partial } = file;
  const missing = partial?.reason === "unresolved_schema";
  return (
    <div className="space-y-1 rounded-md bg-red-dim p-3">
      {ref ? (
        <>
          <p className="text-red">Unresolved schema reference in the {ref.side} on {ref.lines.length === 1 ? "line" : "lines"} {ref.lines.join(", ")}
            {ref.omitted ? ` and ${ref.omitted} more` : ""}.</p>
          <p>Check the <code>$ref</code> against <code>components.schemas</code>. Restore the definition or correct the pointer.</p>
        </>
      ) : (
        <>
          <p className="whitespace-pre-wrap text-red">{file.error || "The file could not be compared."}</p>
          <p>Check the contract and its imports in both versions.</p>
        </>
      )}
      <p>{pinned || ref?.side === "baseline"
        ? "Start a new comparison with the corrected revision."
        : "Save your corrections, then choose Check again."}</p>
      {partial && (
        <section className="mt-3 space-y-2 rounded-lg border border-amber/30 bg-bg-raised p-3">
          <h4 className="font-semibold text-amber">{missing ? "Possible changes outside paths using this reference" : "Possible changes outside the duplicate paths"}</h4>
          <p>Tessera excluded {missing ? "" : "all copies of "}{partial.excluded_paths} {missing ? "" : "repeated "}{partial.excluded_paths === 1 ? "path" : "paths"} from both versions. Confirm these hints after repairing the contract.</p>
          <ReviewList rows={partial.hints} label="provisional hints" placeholder="Search provisional hints"
            filter={(rows, query) => {
              const term = query.trim().toLowerCase();
              return rows.filter(row => [row.operation, row.rule, row.field_path, row.summary]
                .some(value => value?.toLowerCase().includes(term)));
            }}>
            {visible => (
              <ul className="divide-y divide-line">
                {visible.map((hint, index) =>
                  <li key={index} className="flex flex-wrap items-baseline gap-x-3 py-1.5">
                    <code className="font-semibold text-t1">{hint.operation}</code>
                    {hint.field_path && <code>{hint.field_path}</code>}
                    <span className="text-amber">{hint.summary}</span>
                    {hint.suggested_test && <p className="w-full text-t1">{hint.suggested_test}</p>}
                  </li>)}
              </ul>
            )}
          </ReviewList>
          {!!partial.omitted_hints && <p>{partial.omitted_hints} more hints omitted.</p>}
        </section>
      )}
    </div>
  );
}

function SourceCallers({ file, report }: { file: ExploreReviewFile; report: ExploreReview }) {
  const callers = file.callers ?? [];
  return (
    <section className="space-y-1 rounded-lg border border-line bg-bg p-3">
      <h4 className="font-semibold text-t1">
        {callers.length ? `Possible callers (${callers.length})` : "No caller verified"} · base <code>{report.base_commit?.slice(0, 12) || report.base}</code>
      </h4>
      <p>{report.caller_scan?.summary || "These matches use source at the base commit. Other callers may exist."}</p>
      {file.caller_note && <p className="text-amber">{file.caller_note}</p>}
      {!callers.length && !file.caller_note && (
        <p className="text-amber">This change can still break clients. Check live traffic and callers in other repositories.</p>
      )}
      {!!callers.length && <CallerList callers={callers} />}
    </section>
  );
}

function CallerList({ callers }: { callers: ExploreReviewCaller[] }) {
  return (
    <ReviewPage rows={callers} label="callers">
      {(visible) => (
        <ul className="divide-y divide-line">
          {visible.map((caller, index) => (
            <li key={index} className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5 py-1.5 font-mono text-[11px]">
              <span className="text-t1">{caller.consumer} &rarr; {caller.producer}</span>
              <span className="text-accent">{caller.operation_key}</span>
              <span className="select-all">{caller.evidence || caller.source}</span>
            </li>
          ))}
        </ul>
      )}
    </ReviewPage>
  );
}

function ReviewRoutes({ report, sharedFailure }: { report: ExploreReview; sharedFailure?: boolean }) {
  const { scan, error } = routeResult(report);
  const [open, setOpen] = useState(!report.files?.length);
  const id = useId();
  if (!scan) {
    return (
      <div role="alert" className="space-y-1 rounded-md bg-amber-dim p-3 text-amber">
        <p>{sharedFailure ? "HTTP route check and caller scan unavailable." : "HTTP route check unavailable."} {error}</p>
        <p className="text-t2">Verify the tracked files and local Git revision, then choose Check again.</p>
      </div>
    );
  }
  const heading = routeAdvisory(scan);
  if (!heading) return <p role="status">No missing HTTP route registrations detected in tracked source.</p>;
  return (
    <section aria-label="HTTP route check" className="rounded-lg border border-line-strong bg-amber-dim p-3">
      {!!report.files?.length && (
        <div className="flex flex-wrap items-center justify-between gap-x-2">
          <h3 aria-live="polite" className="font-semibold text-amber">{heading}</h3>
          <button type="button" className="py-1 font-medium text-accent hover:underline" aria-expanded={open}
            aria-controls={id} onClick={() => setOpen(!open)}>
            {open ? "Hide routes" : "Show routes"}
          </button>
        </div>
      )}
      <div id={id} hidden={!open} className="space-y-2">
        {scan.go_error_branches_skipped && <p>Some error branches could not be checked. Review the changed handlers directly.</p>}
        {!!scan.go_error_branches?.length && (
          <section className="space-y-2 rounded-md bg-bg p-3 [overflow-wrap:anywhere]">
            <h4 className="font-semibold text-t1">Changed error handling</h4>
            <p>Check that the handler returns the indicated status. Test both a refusal and a permitted request in isolation, then check for side effects.</p>
            <ReviewPage rows={scan.go_error_branches} label="error branch changes">
              {(rows) => rows.map(({ service_name, route, file, before, after }) => (
                <div key={JSON.stringify([service_name, route, before?.error_symbol, after?.error_symbol])} className="space-y-1 border-t border-line pt-2">
                  <p><code className="text-t1">{route}</code> · {service_name}</p>
                  <p><code className="text-amber">{after?.error_symbol ?? before?.error_symbol}</code></p>
                  {before && <p>Base · {before.writer} received {before.status_argument} at <code>{file}:{before.status_line}</code></p>}
                  {after
                    ? <p>Candidate · {after.writer} takes {after.status_argument} at <code>{file}:{after.status_line}</code></p>
                    : <p>Branch no longer recognized. Check for a refactor.</p>}
                </div>
              ))}
            </ReviewPage>
          </section>
        )}
        {!!scan.new_route_calls?.length && (
          <section className="space-y-1 rounded-md bg-bg p-3 [overflow-wrap:anywhere]">
            <h4 className="font-semibold text-t1">Calls to newly registered routes</h4>
            <p>Try the updated client against the previous server. Verify the fallback before deploying the client first or rolling back the server.</p>
            <ReviewPage rows={scan.new_route_calls} label="calls to new routes">
              {(calls) => calls.map(c => (
                <p key={JSON.stringify([c.producer, c.operation, c.consumer])}>
                  {c.consumer} at <code>{c.call}</code> → <code className="text-amber">{c.operation}</code> on {c.producer} at <code>{c.registration}</code>
                </p>
              ))}
            </ReviewPage>
          </section>
        )}
        {!!scan.response_maps?.length && (
          <ReviewPage rows={scan.response_maps} label="response changes">
            {(visible) => visible.map((change) => (
              <section key={JSON.stringify([change.service_name, change.route])} className="space-y-1 rounded-md bg-bg p-3 [overflow-wrap:anywhere]">
                <h4 className="font-semibold text-t1"><code>{change.route}</code> · {change.service_name}</h4>
                {change.unresolved ? (
                  <p className="text-amber">Could not trace the Go response from {change.base}. Compare the actual responses.</p>
                ) : (
                  <>
                    {!!change.removed?.length && <ReviewPage rows={change.removed} label="removed keys">
                      {(keys) => keys.map((key) => (
                        <p key={key.field}>
                          Removed <code className="text-amber">{key.field}</code> · Base <code>{key.location}</code> → Updated response <code>{change.target}</code>
                        </p>
                      ))}
                    </ReviewPage>}
                    {!!change.changed_types?.length && <>
                      <p>Test both rollout orders. Check the decoded value even on HTTP 200.</p>
                      <ReviewPage rows={change.changed_types} label="response type changes">
                        {(keys) => keys.map((key) => (
                          <p key={key.field}>
                            <code className="text-amber">{key.field}</code> · {key.json_type} at <code>{key.location}</code> → {key.target_type} at <code>{key.target}</code>
                          </p>
                        ))}
                      </ReviewPage>
                    </>}
                    {!!change.made_optional?.length && <>
                      <p>Check whether zero or empty values omit these fields.</p>
                      <ReviewPage rows={change.made_optional} label="newly optional keys">
                        {(keys) => keys.map((key) => (
                          <p key={key.field}>
                            Newly optional <code className="text-amber">{key.field}</code> · Base <code>{key.location}</code> → Updated tag <code>{key.target}</code>
                          </p>
                        ))}
                      </ReviewPage>
                    </>}
                    {(!!change.removed?.length || !!change.made_optional?.length) && (
                      <p>Test the old client with these keys absent. Call sites alone cannot prove field usage.</p>
                    )}
                    {!!change.new_reads?.length && <>
                      <p>Test the updated client against the previous server at <code>{change.base}</code>. Check the fallback before deploying the client first.</p>
                      <ReviewPage rows={change.new_reads} label="new client reads">
                        {(reads) => reads.map(({ consumer, possible_read: read, key }) => (
                          <p key={JSON.stringify([consumer, key.field])}>
                            {consumer} may read <code className="text-amber">{key.field}</code> at <code>{read.location}</code> · Added at <code>{key.location}</code>
                          </p>
                        ))}
                      </ReviewPage>
                    </>}
                  </>
                )}
                {!!change.callers?.length && <CallerList callers={change.callers} />}
              </section>
            ))}
          </ReviewPage>
        )}
        {!!scan.removed.length && <>
          <p>Check the base handlers and callers below for moves, renames or dynamic routes.</p>
          <ReviewList rows={scan.removed} label="routes" placeholder="Search routes, tests, probes or callers" filter={filterReviewRoutes}
            showSearch={scan.removed.some((route) =>
              !!route.possible_move || !!route.test_references?.length || (route.callers?.length ?? 0) > pageSize || (route.probes?.length ?? 0) > pageSize)}>
            {(visible) => visible.map((route, index) => <RouteEvidence key={index} route={route} head={report.head_commit} />)}
          </ReviewList>
        </>}
      </div>
    </section>
  );
}

function RouteEvidence({ route, head }: { route: ExploreReviewRoute; head?: string }) {
  const callers = route.callers ?? [];
  return (
    <section aria-label={`${route.service_name} ${route.route}`} className="space-y-1 rounded-md bg-bg p-3">
      <h4 className="flex flex-wrap gap-x-2 font-medium text-t1">
        <code>{route.route}</code>
        <span>{route.service_name}</span>
      </h4>
      <p>Previous registration · <code className="select-all">{route.location}</code></p>
      {route.possible_move && (
        <div className="space-y-1 border-l-2 border-amber/50 pl-3 [overflow-wrap:anywhere]">
          <p className="font-medium text-amber">Possible move to <code>{route.possible_move.route}</code></p>
          <p>Updated registration · <code className="select-all">{route.possible_move.registration}</code></p>
          <p>Both versions register <code>{route.possible_move.target_handler.name}</code> in{" "}
            <code>{route.possible_move.target_handler.file}</code> · Line {route.possible_move.base_handler.start} → {route.possible_move.target_handler.start}</p>
          <p>Test both requests. A matching handler name cannot establish compatibility.</p>
        </div>
      )}
      {route.probes?.length ? (
        <>
          <p className="text-amber">{head ? "Check whether these probes at the head commit still need the previous handler."
            : "Check these probes in the working tree before removing the handler."}</p>
          <ReviewPage rows={route.probes} label="probes">
            {(visible) => visible.map((p, index) => (
              <p key={index}>
                {p.kind} · {p.chart ? `Helm chart ${p.chart} (render to verify)` :
                  [p.namespace, p.workload].filter(Boolean).join("/")} · <code className="select-all">{p.location}</code>
              </p>
            ))}
          </ReviewPage>
        </>
      ) : route.guidance && <p className="text-amber">{route.guidance}</p>}
      {!!route.test_references?.length && (
        <div className="space-y-1 rounded border border-line bg-bg-raised p-2">
          <p className="font-medium text-t1">Changed tests mentioning this method and path</p>
          {route.test_references.map(site => <p key={site}><code className="select-all">{site}</code></p>)}
          <p>Check which service the test covers and what it expects. Tessera has not run it.</p>
        </div>
      )}
      {(route.spec_path || route.operation) && (
        <p>OpenAPI · <code>{[route.spec_path, route.operation !== route.route && route.operation].filter(Boolean).join(" · ")}</code></p>
      )}
      {callers.length ? (
        <>
          <p className="font-medium text-t1">Possible callers ({callers.length})</p>
          <CallerList callers={callers} />
        </>
      ) : (
        <p>No matching callers found. Check live traffic and other repositories.</p>
      )}
    </section>
  );
}
