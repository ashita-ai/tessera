import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { GitBranchIcon } from "@/components/shared/Icons";
import { Modal } from "@/components/shared/Modal";
import { api, type ExploreSession, type ExploreHistory, type HistoryEntry, type ServiceGraph, type ExploreReview } from "@/lib/api";
import { reviewBase, reviewMatchesSession, reviewSubtitle } from "@/lib/exploreReview";
import { historyMapContext, historyMatchesSession } from "@/lib/exploreHistory";
import { extractErrorMessage } from "@/lib/utils";
import { ReviewHistory } from "./ExploreReviewHistory";

const Comparison = lazy(() => import("./ExploreReview").then(m => ({ default: m.Comparison })));

type Result<T> = { status: "pending" } | { status: "failed"; message: string } | { status: "done"; data: T };
export type ReviewState = Result<ExploreReview> & { routes: boolean };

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
            <Suspense fallback={<p role="status">Loading comparison…</p>}>
              <Comparison state={state} base={comparisonBase} head={reviewHead}
                graph={context && !context.matchesMap ? undefined : graph}
                check={(routes) => check(routes, selected?.entry)}
                historyAction={!selected && (
                  <button ref={recent} type="button" className="py-2 font-medium text-accent hover:underline" onClick={showHistory}>
                    Recent changes
                  </button>
                )} />
            </Suspense>
          )}
        </div>
      </Modal>
    </>
  );
}
