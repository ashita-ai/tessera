import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { DiffChangeList } from "@/components/diff/DiffViewer";
import { ProtocolBadge } from "@/components/shared/Badges";
import { GitBranchIcon, RefreshIcon } from "@/components/shared/Icons";
import { Modal } from "@/components/shared/Modal";
import { api, type ExploreSession, type ExploreHistory, type HistoryEntry, type ServiceGraph, type ExploreReview, type ExploreReviewCaller, type ExploreReviewFile, type ExploreReviewRoute } from "@/lib/api";
import { freezeHeading, filesWithBreakingRule, filterReviewChanges, filterReviewFiles, filterReviewRoutes, reviewBase, reviewChanges, reviewMatchesSession, reviewSubtitle, reviewSummary, routeAdvisory, routeResult, type ReviewRow } from "@/lib/exploreReview";
import { historyMapContext, historyMatchesSession } from "@/lib/exploreHistory";
import { cn, extractErrorMessage } from "@/lib/utils";
import { pageSize, ReviewList, ReviewPage } from "./ExploreReviewList";
import { ReviewHistory } from "./ExploreReviewHistory";
import { ReviewFocus } from "./ReviewFocus";
import { ReviewWire } from "./ExploreReviewWire";

type Result<T> = { status: "pending" } | { status: "failed"; message: string } | { status: "done"; data: T };
type ReviewState = Result<ExploreReview> & { routes: boolean };

// Both maps open the same repository-wide comparison. Reset any pending
// review when a new preview reuses the local server address.
export function ExploreReviewAction({ session, graph }: { session: ExploreSession; graph?: ServiceGraph }) {
  const base = reviewBase(session);
  if (!base || !session.session_id) return null;
  const { session_id, name, review_head: head } = session;
  return <ReviewDialog sessionId={session_id} graph={graph} key={JSON.stringify([session_id, name, base, head])} project={name} base={base} head={head} />;
}

function ReviewDialog({ sessionId, project, base, head, graph }: { sessionId: string; project: string; base: string; head?: string; graph?: ServiceGraph }) {
  const [original, setOriginal] = useState<ReviewState>();
  const [history, setHistory] = useState<Result<ExploreHistory>>();
  const [selected, setSelected] = useState<{ entry: HistoryEntry; review: ReviewState }>();
  const request = useRef<AbortController | null>(null);
  const recent = useRef<HTMLButtonElement>(null);
  const backToOriginal = useRef<HTMLButtonElement>(null);
  const backToHistory = useRef<HTMLButtonElement>(null);
  const entryButton = useRef<HTMLButtonElement | null>(null);
  useEffect(() => () => request.current?.abort(), []);

  // All three views share a single explicit, cancellable request. A slow
  // response must never replace a view the reviewer has returned to.
  const run = async <T,>(load: (signal: AbortSignal) => Promise<T>, save: (result: Result<T>) => void) => {
    if (request.current) return;
    const controller = new AbortController();
    request.current = controller;
    save({ status: "pending" });
    try {
      const data = await load(controller.signal);
      if (!controller.signal.aborted) save({ status: "done", data });
    } catch (error) {
      if (!controller.signal.aborted) save({ status: "failed", message: extractErrorMessage(error) });
    } finally {
      if (request.current === controller) request.current = null;
    }
  };
  const cancel = () => {
    request.current?.abort();
    request.current = null;
  };
  const close = () => {
    cancel();
    setOriginal(undefined);
    setSelected(undefined);
    setHistory(undefined);
    entryButton.current = null;
  };
  const check = (routes: boolean, entry?: HistoryEntry) => run(async (signal) => {
    const report = await api.exploreReview(signal, sessionId, routes, entry?.head_commit);
    if (!reviewMatchesSession(report, entry?.base_commit ?? base, entry?.head_commit ?? head)) {
      throw new Error("The review used a different Git revision. Reload the map before comparing again.");
    }
    return report;
  }, (result) => {
    const review = { ...result, routes };
    if (entry) setSelected({ entry, review });
    else setOriginal(review);
  });
  const showHistory = () => {
    entryButton.current = null;
    void run(async (signal) => {
      const data = await api.exploreHistory(signal, sessionId);
      if (!historyMatchesSession(data, head)) {
        throw new Error("History did not match this Git snapshot. Reload the map and try again.");
      }
      return data;
    }, setHistory);
    requestAnimationFrame(() => backToOriginal.current?.focus());
  };
  const showEntry = (entry: HistoryEntry, trigger: HTMLButtonElement) => {
    entryButton.current = trigger;
    void check(!!(entry.missing_registrations || entry.removed_response_keys || entry.response_keys_made_optional || entry.new_response_reads || entry.response_maps_unresolved), entry);
    requestAnimationFrame(() => backToHistory.current?.focus());
  };
  const showList = !!history && !selected;
  const state = selected?.review ?? original;
  const comparisonBase = selected?.entry.base_commit ?? base;
  const context = selected && historyMapContext(selected.entry, head);
  const reviewHead = selected?.entry.head_commit ?? head;

  return (
    <>
      <button type="button" aria-haspopup="dialog" onClick={() => check(false)}
        className="inline-flex items-center gap-1.5 rounded-md bg-accent px-3 py-2 font-semibold text-bg hover:opacity-90">
        <GitBranchIcon className="h-3.5 w-3.5" /> Review changes
      </button>
      <button type="button" aria-haspopup="dialog" onClick={showHistory}
        className="min-h-6 font-medium text-accent hover:underline">
        Recent changes
      </button>
      <Modal open={!!original || !!history} onClose={close} size="xl" title={showList ? "Recent changes" : "Review changes"}
        subtitle={showList ? project : reviewSubtitle(project, comparisonBase, reviewHead)}>
        <div className="space-y-3 text-xs leading-relaxed text-t2">
          {history && (
            <div hidden={!showList} className="space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-x-3">
                <button type="button" ref={backToOriginal} className="py-1 font-medium text-accent hover:underline"
                  onClick={() => {
                    cancel();
                    setHistory(undefined);
                    entryButton.current = null;
                    if (!original) void check(false);
                    requestAnimationFrame(() => recent.current?.focus());
                  }}>
                  {original ? "Back to original review" : head ? "Review selected range" : "Review working tree"}
                </button>
                {history.status === "done" && (
                  <button type="button" className="py-1 font-medium text-accent hover:underline" onClick={showHistory}>
                    Refresh history
                  </button>
                )}
              </div>
              {/* Keep the search, page and trigger intact while inspecting a commit. */}
              <ReviewHistory history={history.status === "done" ? history.data : undefined}
                error={history.status === "failed" ? history.message : undefined} retry={showHistory} select={showEntry} />
            </div>
          )}
          {context && (
            <div className="flex flex-wrap items-center gap-x-3">
              <button type="button" ref={backToHistory} className="py-1 font-medium text-accent hover:underline"
                onClick={() => {
                  cancel();
                  setSelected(undefined);
                  requestAnimationFrame(() => entryButton.current?.focus());
                }}>
                Back to history
              </button>
              <p>{context.note}</p>
            </div>
          )}
          {!showList && state && (
            <Comparison state={state} base={comparisonBase} head={reviewHead}
              graph={context && !context.matchesMap ? undefined : graph}
              check={(routes) => check(routes, selected?.entry)}
              historyAction={!selected && (
                <button ref={recent} type="button" className="py-2 font-medium text-accent hover:underline" onClick={showHistory}>
                  Recent changes
                </button>
              )} />
          )}
        </div>
      </Modal>
    </>
  );
}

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
  const routeOnly = state.routes && report && !summary?.rows.length ? routeAdvisory(routeResult(report).scan) : undefined;
  const contractRisk = !!(summary?.breaking || summary?.invalid);
  const freeze = report?.brief?.freeze;
  const wireFirst = !!summary?.wire?.advisory && !contractRisk && !routeOnly && !freeze;
  const blocked = contractRisk || report?.brief?.gate === "fail";
  const advisory = routeOnly || wireFirst || report?.brief?.status === "needs_review";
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
          {!report.files.length && !routeOnly && <p>No tracked API specification changed. The catalog may include inferred drafts.</p>}
          <p>Route checks look for missing handlers. They cannot verify behavior such as pagination or field use.</p>
          <details>
            <summary className="cursor-pointer font-medium text-accent">Use this baseline in CI</summary>
            <p className="my-1">Run from the same project directory with both commits available. This compares the checked-out commit with the frozen base.</p>
            <code className="block select-all rounded bg-bg p-2 text-t1">tessera review --freeze --base {report.base_commit} --head HEAD -f brief</code>
          </details>
        </div>
      )}
      {report?.brief && <ReviewFocus brief={report.brief} />}
      {summary?.wire && <ReviewWire graph={graph} wire={summary.wire} lead={wireFirst} head={head} />}
      {report && state.routes && <ReviewRoutes report={report} sharedFailure={sharedFailure} />}
      {summary?.callerError && !sharedFailure && (
        <p role="alert" className="rounded-md bg-amber-dim p-3 text-amber">
          Caller scan unavailable. {summary.callerError} Verify affected callers before shipping.
        </p>
      )}
      {summary && report && (summary.rows.length ? (
        <ReviewFiles rows={summary.rows} report={report} callerError={!!summary.callerError} />
      ) : !state.routes && !report.brief && (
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
