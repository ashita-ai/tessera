import { Fragment, useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { DiffChangeList } from "@/components/diff/DiffViewer";
import { ProtocolBadge } from "@/components/shared/Badges";
import { GitBranchIcon, RefreshIcon } from "@/components/shared/Icons";
import { Modal } from "@/components/shared/Modal";
import { api, type ExploreReview, type ExploreReviewFile } from "@/lib/api";
import { filterReviewFiles, reviewChanges, reviewSummary, type ReviewRow } from "@/lib/exploreReview";
import { cn, extractErrorMessage } from "@/lib/utils";

type ReviewState = { status: "pending" } | { status: "failed"; message: string } | { status: "done"; report: ExploreReview };

export function ExploreReviewAction({ project, base }: { project: string; base: string }) {
  const [state, setState] = useState<ReviewState>();
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);

  // A comparison reads the live working tree. Only an explicit user action
  // starts one, and closing the dialog discards its entire result.
  const check = async () => {
    if (request.current) return;
    const controller = new AbortController();
    request.current = controller;
    setState({ status: "pending" });
    try {
      const report = await api.exploreReview(controller.signal);
      if (!controller.signal.aborted) setState({ status: "done", report });
    } catch (error) {
      if (!controller.signal.aborted) setState({ status: "failed", message: extractErrorMessage(error) });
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

  return (
    <>
      <button type="button" aria-haspopup="dialog" onClick={check}
        className="inline-flex items-center gap-1 font-medium text-accent hover:underline">
        <GitBranchIcon className="h-3.5 w-3.5" /> Review changes
      </button>
      <Modal open={!!state} onClose={close} size="xl" title="Review changes"
        subtitle={`${project} · Compare tracked contracts in the working tree with ${base}. New files must be staged.`}>
        <div className="space-y-3 text-xs leading-relaxed text-t2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div role="status" className="min-w-0">
              <h3 className={cn("text-sm font-semibold", summary?.breaking || summary?.invalid ? "text-red" : "text-t1")}>
                {state?.status === "pending" ? "Checking local changes…" : summary?.headline ?? "Review unavailable"}
              </h3>
              <p>
                {!!summary?.rows.length && `${summary.rows.length} ${summary.rows.length === 1 ? "file" : "files"} · `}
                Git base <code className="text-t1">{report?.base || base}</code>
                {report?.base_commit && <> · <code title={report.base_commit}>{report.base_commit.slice(0, 12)}</code></>}
              </p>
            </div>
            <button type="button" onClick={check} aria-disabled={state?.status === "pending"}
              className="inline-flex items-center gap-1.5 rounded-md border border-line-strong bg-bg px-3 py-2 font-medium text-accent hover:bg-bg-hover aria-disabled:opacity-50">
              <RefreshIcon className="h-3.5 w-3.5" /> Check again
            </button>
          </div>
          {state?.status === "failed" && <p role="alert" className="rounded-md bg-amber-dim p-3 text-amber">{state.message}</p>}
          {summary?.callerError && (
            <p role="alert" className="rounded-md bg-amber-dim p-3 text-amber">
              Caller scan unavailable. {summary.callerError} Verify affected callers before shipping.
            </p>
          )}
          {summary && report && (summary.rows.length ? (
            <ReviewFiles rows={summary.rows} report={report} callerError={!!summary.callerError} />
          ) : (
            <p>Stage new contract files with <code className="text-t1">git add</code>, then choose Check again.</p>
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

interface ReviewFilesProps {
  rows: ReviewRow[];
  report: ExploreReview;
  callerError: boolean;
}

function ReviewFiles({ rows, report, callerError }: ReviewFilesProps) {
  const [query, setQuery] = useState("");
  const search = useRef<HTMLInputElement>(null);
  const filtered = useMemo(() => filterReviewFiles(rows, query), [rows, query]);
  return (
    <>
      {(rows.length > pageSize || rows.some(({ file }) => (file.callers?.length ?? 0) > pageSize)) && (
        <input ref={search} type="search" aria-label="Search files or callers" placeholder="Search files or callers"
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
        <ReviewPage key={query} rows={filtered} label="files">
          {(visible) => <FileSelection rows={visible} report={report} callerError={callerError} />}
        </ReviewPage>
      ) : (
        <p role="status">No matching files.{" "}
          <button type="button" className="text-accent hover:underline"
            onClick={() => { setQuery(""); search.current?.focus(); }}>Clear search</button>
        </p>
      )}
    </>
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
      {!!callers.length && (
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
      )}
    </section>
  );
}
