import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError, type AckResponse, type Acknowledgment } from "@/lib/api";
import { afterResponse, responseDraft, responseInput, responseState, unchangedResponse, type ResponseDraft } from "@/lib/responseDraft";
import { cn, extractErrorMessage, formatTimestamp } from "@/lib/utils";
import { useToast } from "@/components/shared/Toast";

interface Props {
  reviewId: string;
  consumerId: string;
  name: string;
  saved?: Acknowledgment;
  canRespond: boolean;
  offerReady: boolean;
  signedKeys: string[];
  busy: boolean;
  refreshFailed: boolean;
  retry: () => void;
  respond: (input: ReturnType<typeof responseInput>) => Promise<string>;
}

const actions = [
  { response: "ready", label: "Ready", active: "border-accent text-accent" },
  { response: "approved", label: "Approve", active: "border-green text-green" },
  { response: "migrating", label: "Migrating", active: "border-amber bg-amber-dim text-amber" },
  { response: "blocked", label: "Block", active: "border-red bg-red-dim text-red" },
] as const;

// Keep unsent text in this tab's in-memory cache across a service visit.
// Each consumer card is mounted for one review and service. Preserve its
// original revision so returning after a concurrent change requires review.
function useResponseDraft(review: string, consumer: string, saved?: Acknowledgment) {
  const client = useQueryClient();
  const [draft, setDraft] = useState(() =>
    client.getQueryData<ResponseDraft>(["response-draft", review, consumer]) ?? responseDraft(saved));
  const latest = useRef(draft);
  useLayoutEffect(() => { latest.current = draft; }, [draft]);
  useLayoutEffect(() => () => {
    const queryKey = ["response-draft", review, consumer];
    const value = latest.current;
    if (value.notes || value.deadline || value.copied || value.superseded === value.revision) {
      client.setQueryData(queryKey, value);
    } else {
      client.removeQueries({ queryKey, exact: true });
    }
  }, [client, review, consumer]);
  return [draft, setDraft] as const;
}

export function ConsumerResponse({ reviewId, consumerId, name, saved, canRespond, offerReady, signedKeys, busy, refreshFailed, retry, respond }: Props) {
  const toast = useToast();
  const [draft, setDraft] = useResponseDraft(reviewId, consumerId, saved);
  const [sending, setSending] = useState(false);
  const notes = useRef<HTMLTextAreaElement>(null);
  const notice = useRef<HTMLDivElement>(null);
  const rejectedButton = useRef<Element | null>(null);
  const dirty = !!(draft.notes || draft.deadline || draft.copied);
  const state = responseState(draft, saved);
  const disabled = !canRespond || busy || sending || refreshFailed || state !== "current";

  // A rejection can insert the explanation above the viewport. Move focus
  // there only if the reviewer hasn't resumed editing during the request.
  useEffect(() => {
    if (sending || !rejectedButton.current) return;
    if (document.activeElement === rejectedButton.current) notice.current?.focus();
    rejectedButton.current = null;
  }, [sending, draft.superseded]);

  const send = async (response: AckResponse) => {
    if (disabled || unchangedResponse(draft, response, saved)) return;
    const target = document.activeElement;
    setSending(true);
    try {
      const revision = await respond(responseInput(consumerId, draft, response, saved));
      setDraft((current) => afterResponse(current, draft, response, revision));
    } catch (error) {
      if (error instanceof ApiError && error.code === "ACKNOWLEDGMENT_STALE") {
        rejectedButton.current = target;
        setDraft((current) => afterResponse(current, draft, response));
      } else {
        toast.error("Failed to record acknowledgment", extractErrorMessage(error));
      }
    } finally {
      setSending(false);
    }
  };

  const reconcile = (choice: "keep" | "discard" | "copy") => {
    const next = responseDraft(saved, choice === "copy");
    setDraft(choice === "keep" ? { ...next, notes: draft.notes, deadline: draft.deadline } : next);
    notes.current?.focus();
  };

  return (
    <>
      {saved && (
        <div className="mt-2 space-y-1 rounded bg-bg-raised px-2.5 py-2 text-[11px] text-t2">
          <p className="font-medium text-t1">Saved response · {saved.response}</p>
          <p className="font-mono text-[10px] text-t3">{saved.actor || "reviewer"} · {formatTimestamp(saved.responded_at)}</p>
          {saved.migration_deadline && (
            <p className="text-amber">Migration due {new Date(saved.migration_deadline).toLocaleString()}</p>
          )}
          {saved.notes && <p className="whitespace-pre-wrap">{saved.notes}</p>}
          {canRespond && !disabled && !dirty && (saved.notes || saved.migration_deadline) && (
            <button type="button" className="py-1 text-accent hover:underline" onClick={() => reconcile("copy")}>
              Copy into draft
            </button>
          )}
        </div>
      )}

      {canRespond ? (
        <div role="group" aria-label={`Respond for ${name}`} className="mt-3 space-y-2 border-t border-line pt-2.5">
          {!sending && (state === "waiting" || (refreshFailed && (dirty || state === "changed"))) && (
            <div ref={notice} tabIndex={-1} className="rounded bg-amber-dim p-2 text-xs text-amber">
              <p role="alert">Refresh the saved response before submitting again. {dirty && "Your draft is still here."}</p>
              <button type="button" className="mt-1 py-1 font-medium text-accent hover:underline" onClick={retry}>
                Refresh response
              </button>
            </div>
          )}
          {!sending && !refreshFailed && state === "changed" && (
            <div key={saved?.id} ref={notice} tabIndex={-1} className="space-y-1 rounded bg-amber-dim p-2 text-xs leading-relaxed text-t2">
              <p role="alert" className="font-medium text-amber">
                Response changed for {name}. {draft.superseded === draft.revision && "Your response was not saved."}
              </p>
              <p>Review the saved response above. Continuing here won’t submit anything.</p>
              <div className="flex flex-wrap gap-x-3 font-medium text-accent">
                <button type="button" className="py-1 hover:underline" onClick={() => reconcile("keep")}>
                  {dirty ? "Keep my draft" : "I’ve reviewed the response"}
                </button>
                {dirty && (
                  <button type="button" className="py-1 hover:underline" onClick={() => reconcile("discard")}>
                    Discard my draft
                  </button>
                )}
              </div>
            </div>
          )}
          <textarea
            ref={notes}
            rows={2}
            aria-label={`Notes for ${name}`}
            value={draft.notes}
            onChange={(event) => {
              const value = event.target.value;
              setDraft((current) => ({ ...current, notes: value }));
            }}
            placeholder="Optional notes or migration plan…"
            className="block w-full rounded border border-line bg-bg-raised px-2.5 py-1 text-xs text-t1 placeholder:text-t3"
          />
          <label className="block text-[11px] text-t2">
            Migration deadline (optional, local time)
            <input
              type="datetime-local"
              value={draft.deadline}
              onChange={(event) => {
                const value = event.target.value;
                setDraft((current) => ({ ...current, deadline: value }));
              }}
              className="mt-1 block w-full min-w-0 rounded border border-line bg-bg-raised px-2 py-1 text-xs text-t1 [color-scheme:dark]"
            />
          </label>
          {dirty && state === "current" && !sending && (
            <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-t2">
              <span>Unsent draft · this tab only</span>
              <button type="button" className="py-1 text-accent hover:underline" onClick={() => reconcile("discard")}>
                Discard draft
              </button>
            </div>
          )}
          {sending && <p role="status" className="text-xs text-t2">Updating response…</p>}
          <div className="flex flex-wrap gap-1.5">
            {signedKeys.length > 0 && (
              <div className="w-full space-y-1 rounded border border-line bg-bg-raised p-2 text-xs text-t2 [overflow-wrap:anywhere]">
                <p className="font-medium text-t1">Signed checks required for approval</p>
                <p>Check the reports against the proposal with <code>tessera release verify-check</code>. Use <code>tessera changeset ack</code> with one <code>--attestation</code> file per key.</p>
                {offerReady && <p>Choose <code>--response ready</code> to require the producer to publish separately.</p>}
                {signedKeys.map((key) => <code key={key} className="block text-[11px]">{key}</code>)}
              </div>
            )}
            {actions.filter(({ response }) => {
              if (response === "ready") return offerReady && !signedKeys.length;
              if (response === "approved") return !signedKeys.length && saved?.response !== "ready";
              return true;
            }).map(({ response, label, active }) => (
              <button key={response} type="button" aria-pressed={saved?.response === response} aria-disabled={disabled || unchangedResponse(draft, response, saved)}
                onClick={() => void send(response)}
                className={cn(
                  "flex-1 whitespace-nowrap rounded border px-1.5 py-2 text-xs font-medium aria-disabled:cursor-not-allowed aria-disabled:opacity-50",
                  saved?.response === response ? active : "border-line bg-bg-raised text-t2 hover:border-line-strong hover:text-t1",
                )}>
                {response === "approved" && saved?.response === response ? "Approve again" : label}
              </button>
            ))}
          </div>
        </div>
      ) : dirty && (
        <div className="mt-2 whitespace-pre-wrap rounded bg-bg-raised p-2 text-xs text-t2">
          <p className="font-semibold text-amber">Unsent draft</p>
          <p>{draft.notes}</p>
          {draft.deadline && <p>{draft.deadline}</p>}
        </div>
      )}
    </>
  );
}
