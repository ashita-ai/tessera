import { Fragment, useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { DiffChangeList } from "@/components/diff/DiffViewer";
import { ProtocolBadge } from "@/components/shared/Badges";
import { GitBranchIcon, RefreshIcon } from "@/components/shared/Icons";
import { Modal } from "@/components/shared/Modal";
import { api, type ExploreReview, type ExploreReviewCaller, type ExploreReviewFile, type ExploreReviewRoute } from "@/lib/api";
import { filterReviewFiles, filterReviewRoutes, reviewChanges, reviewSummary, routeResult, type ReviewRow } from "@/lib/exploreReview";
import { cn, extractErrorMessage } from "@/lib/utils";

type ReviewState = { routes: boolean } & (
  { status: "pending" } | { status: "failed"; message: string } | { status: "done"; report: ExploreReview }
);

export function ExploreReviewAction({ project, base }: { project: string; base: string }) {
  const [state, setState] = useState<ReviewState>();
  const request = useRef<AbortController | null>(null);
  const again = useRef<HTMLButtonElement>(null);
  useEffect(() => () => request.current?.abort(), []);

  // A comparison reads the live working tree. Only an explicit user action
  // starts one, and closing the dialog discards its entire result.
  const check = async (routes: boolean) => {
    if (request.current) return;
    const controller = new AbortController();
    request.current = controller;
    setState({ status: "pending", routes });
    try {
      const report = await api.exploreReview(controller.signal, routes);
      if (!controller.signal.aborted) setState({ status: "done", report, routes });
    } catch (error) {
      if (!controller.signal.aborted) setState({ status: "failed", message: extractErrorMessage(error), routes });
    } finally {
      if (request.current === controller) request.current = null;
    }
  };
  const close = () => {
    request.current?.abort();
    request.current = null;
    setState(undefined);
  };
  const report = state?.status === "done" ? state.report : undefined;
  const summary = useMemo(() => report && reviewSummary(report), [report]);
  const checking = state?.routes ? "Checking contracts and HTTP routes…" : "Checking local changes…";
  const sharedFailure = state?.routes && !!summary?.callerError && summary.callerError === report?.route_scan?.error;
  const routeOnly = state?.routes && report && !summary?.rows.length ? routeResult(report).scan?.removed.length : 0;

  return (
    <>
      <button type="button" aria-haspopup="dialog" onClick={() => check(false)}
        className="inline-flex items-center gap-1 font-medium text-accent hover:underline">
        <GitBranchIcon className="h-3.5 w-3.5" /> Review changes
      </button>
      <Modal open={!!state} onClose={close} size="xl" title="Review changes"
        subtitle={`${project} · Working tree vs ${base}. Stage new files to include them.`}>
        <div className="space-y-3 text-xs leading-relaxed text-t2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div role="status" className="min-w-0">
              <h3 className={cn("text-sm font-semibold", summary?.breaking || summary?.invalid ? "text-red" : routeOnly ? "text-amber" : "text-t1")}>
                {state?.status === "pending" ? checking : routeOnly ? routeAdvisory(routeOnly) : summary?.headline ?? "Review unavailable"}
              </h3>
              <p>
                {!!summary?.rows.length && `${summary.rows.length} ${summary.rows.length === 1 ? "file" : "files"} · `}
                {!!routeOnly && <>No tracked contract changes · </>}
                Git base <code className="text-t1" title={report?.base_commit}>{report?.base_commit?.slice(0, 12) || base}</code>
              </p>
            </div>
            <div className="flex flex-wrap items-center gap-3">
              {report && !state?.routes && (
                <button type="button" className="py-2 font-medium text-accent hover:underline"
                  onClick={() => {
                    again.current?.focus();
                    void check(true);
                  }}>
                  Check HTTP routes
                </button>
              )}
              <button ref={again} type="button" onClick={() => check(!!state?.routes)} aria-disabled={state?.status === "pending"}
                className="inline-flex items-center gap-1.5 rounded-md border border-line-strong bg-bg px-3 py-2 font-medium text-accent hover:bg-bg-hover aria-disabled:opacity-50">
                <RefreshIcon className="h-3.5 w-3.5" /> Check again
              </button>
            </div>
          </div>
          {state?.status === "failed" && <p role="alert" className="rounded-md bg-amber-dim p-3 text-amber">{state.message}</p>}
          {report && state?.routes && <ReviewRoutes report={report} sharedFailure={sharedFailure} />}
          {summary?.callerError && !sharedFailure && (
            <p role="alert" className="rounded-md bg-amber-dim p-3 text-amber">
              Caller scan unavailable. {summary.callerError} Verify affected callers before shipping.
            </p>
          )}
          {summary && report && (summary.rows.length ? (
            <ReviewFiles rows={summary.rows} report={report} callerError={!!summary.callerError} />
          ) : !state?.routes && (
            <p>Changed a handler without editing its contract? Choose <strong>Check HTTP routes</strong> to find missing registrations.</p>
          ))}
        </div>
      </Modal>
    </>
  );
}

const pageSize = 6;

// Keep large diffs and caller lists out of the DOM until requested.
function ReviewPage<T>({ rows, label, children }: { rows: T[]; label: string; children: (visible: T[]) => ReactNode }) {
  const [page, setPage] = useState(0);
  const start = page * pageSize;
  const end = Math.min(start + pageSize, rows.length);
  return (
    <>
      {rows.length > pageSize && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span role="status">{start + 1}–{end} of {rows.length} {label}</span>
          <div className="flex gap-3">
            <button type="button" className="py-1 text-accent aria-disabled:text-t3" aria-disabled={!page}
              aria-label={`Previous ${label}`} onClick={() => page && setPage(page - 1)}>Previous</button>
            <button type="button" className="py-1 text-accent aria-disabled:text-t3" aria-disabled={end === rows.length}
              aria-label={`Next ${label}`} onClick={() => end < rows.length && setPage(page + 1)}>Next</button>
          </div>
        </div>
      )}
      <Fragment key={page}>{children(rows.slice(start, end))}</Fragment>
    </>
  );
}

interface ReviewListProps<T> {
  rows: T[];
  label: "files" | "routes";
  filter: (rows: T[], query: string) => T[];
  hasManyCallers: boolean;
  children: (visible: T[]) => ReactNode;
}

function ReviewList<T>({ rows, label, filter, hasManyCallers, children }: ReviewListProps<T>) {
  const [query, setQuery] = useState("");
  const search = useRef<HTMLInputElement>(null);
  const filtered = useMemo(() => filter(rows, query), [filter, rows, query]);
  const placeholder = label === "routes" ? "Search routes, probes or callers" : "Search files or callers";
  return (
    <>
      {(rows.length > pageSize || hasManyCallers) && (
        <input ref={search} type="search" aria-label={placeholder} placeholder={placeholder}
          value={query} onChange={(event) => setQuery(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === "Escape" && query) {
              event.preventDefault();
              setQuery("");
            }
          }}
          className="block w-full rounded-md border border-line-strong bg-bg px-3 py-2 text-t1" />
      )}
      {filtered.length ? (
        <ReviewPage key={query} rows={filtered} label={label}>{children}</ReviewPage>
      ) : (
        <p role="status">No matching {label}.{" "}
          <button type="button" className="text-accent hover:underline"
            onClick={() => { setQuery(""); search.current?.focus(); }}>Clear search</button>
        </p>
      )}
    </>
  );
}

interface ReviewFilesProps {
  rows: ReviewRow[];
  report: ExploreReview;
  callerError: boolean;
}

function ReviewFiles({ rows, report, callerError }: ReviewFilesProps) {
  return (
    <ReviewList rows={rows} label="files" filter={filterReviewFiles}
      hasManyCallers={rows.some(({ file }) => (file.callers?.length ?? 0) > pageSize)}>
      {(visible) => <FileSelection rows={visible} report={report} callerError={callerError} />}
    </ReviewList>
  );
}

function FileSelection({ rows, report, callerError }: ReviewFilesProps) {
  const [index, setIndex] = useState(0);
  const selected = rows[index] ?? rows[0];
  const details = useRef<HTMLHeadingElement>(null);
  const id = useId();
  const { file, kind } = selected;
  const changes = reviewChanges(file.diff?.changes ?? []);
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
          <div className="space-y-1 rounded-md bg-red-dim p-3">
            <p className="whitespace-pre-wrap text-red">{file.error || "The file could not be compared."}</p>
            <p>Check the contract and its imports in both versions. Save your corrections, then choose Check again.</p>
          </div>
        ) : (
          <>
            {changes.length !== 1 && file.diff.summary && <p>{file.diff.summary}</p>}
            {changes.length > 1 && callers}
            <ReviewPage rows={changes} label="changes">
              {(visible) => <DiffChangeList changes={visible} />}
            </ReviewPage>
            {changes.length <= 1 && callers}
          </>
        )}
      </section>
    </>
  );
}

function SourceCallers({ file, report }: { file: ExploreReviewFile; report: ExploreReview }) {
  const callers = file.callers ?? [];
  return (
    <section className="space-y-1 rounded-lg border border-line bg-bg p-3">
      <h4 className="font-semibold text-t1">
        Possible callers ({callers.length}) · base <code>{report.base_commit?.slice(0, 12) || report.base}</code>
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

function routeAdvisory(count: number) {
  return `Advisory · ${count} possible route ${count === 1 ? "removal" : "removals"}`;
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
  const count = scan.removed.length;
  if (!count) return <p role="status">No missing HTTP route registrations detected in tracked source.</p>;
  return (
    <section aria-label="HTTP route check" className="rounded-lg border border-line-strong bg-amber-dim p-3">
      {!!report.files?.length && (
        <div className="flex flex-wrap items-center justify-between gap-x-2">
          <h3 aria-live="polite" className="font-semibold text-amber">{routeAdvisory(count)}</h3>
          <button type="button" className="py-1 font-medium text-accent hover:underline" aria-expanded={open}
            aria-controls={id} onClick={() => setOpen(!open)}>
            {open ? "Hide routes" : "Show routes"}
          </button>
        </div>
      )}
      <div id={id} hidden={!open} className="space-y-2">
        <p>Check the base handlers and callers below for moves, renames or dynamic routes.</p>
        <ReviewList rows={scan.removed} label="routes" filter={filterReviewRoutes}
          hasManyCallers={scan.removed.some((route) =>
            (route.callers?.length ?? 0) > pageSize || (route.probes?.length ?? 0) > pageSize)}>
          {(visible) => visible.map((route, index) => <RouteEvidence key={index} route={route} />)}
        </ReviewList>
      </div>
    </section>
  );
}

function RouteEvidence({ route }: { route: ExploreReviewRoute }) {
  const callers = route.callers ?? [];
  return (
    <section aria-label={`${route.service_name} ${route.route}`} className="space-y-1 rounded-md bg-bg p-3">
      <h4 className="flex flex-wrap gap-x-2 font-medium text-t1">
        <code>{route.route}</code>
        <span>{route.service_name}</span>
      </h4>
      <p>Previous handler · <code className="select-all">{route.location}</code></p>
      {route.probes?.length ? (
        <>
          <p className="text-amber">Check these probes in the working tree before removing the handler.</p>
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
