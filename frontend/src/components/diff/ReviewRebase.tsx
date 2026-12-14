import { useEffect, useRef, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "react-router-dom";
import { api, ApiError, type ChangeSet, type RebaseConflict, type RebaseInput } from "@/lib/api";
import { invalidateContracts } from "@/lib/queryInvalidation";
import { checkedRebaseInput, chooseValue, resolutionProgress, type RebaseDraft } from "@/lib/rebase";
import { extractErrorMessage } from "@/lib/utils";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import { RebaseCheck } from "./RebaseCheck";
import { RebaseConflicts } from "./RebaseConflicts";

export function ReviewRebase({ review, baseline, disabled }: { review: ChangeSet; baseline: string; disabled: boolean }) {
  const navigate = useNavigate();
  const toast = useToast();
  const client = useQueryClient();
  const heading = useRef<HTMLHeadingElement>(null);
  const [draft, setDraft] = useState<RebaseDraft>();
  const [conflicts, setConflicts] = useState<RebaseConflict[]>([]);

  const preview = useMutation({
    mutationFn: (input: RebaseDraft) => api.previewRebase(input.id, input.choices),
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) {
        void client.invalidateQueries({ queryKey: ["changeset", review.id] });
      }
    },
  });
  const replace = useMutation({
    mutationFn: (input: RebaseInput) => api.rebaseChangeSet(review.id, input),
    onSettled: () => { void invalidateContracts(client); },
  });

  const start = () => {
    const next = { id: review.id, baseline, choices: {} };
    replace.reset();
    setConflicts([]);
    setDraft(next);
    // Keep the original overlaps for editing after a successful dry run.
    preview.mutate(next, { onSuccess: (result) => setConflicts(result.conflicts ?? []) });
  };
  const close = () => {
    if (replace.isPending) return;
    preview.reset();
    replace.reset();
    setConflicts([]);
    setDraft(undefined);
  };

  const result = preview.variables === draft ? preview.data : undefined;
  const input = checkedRebaseInput(review, baseline, draft, preview.variables, result);
  const error = replace.error || preview.error;
  // Invalid combinations can be edited in place. A stale version or
  // failed write must always start again without the old choices or token.
  const retryChoices = preview.error instanceof ApiError && preview.error.status === 400 && conflicts.length > 0;
  const changedPlan = result?.status === "conflict" && draft && Object.keys(draft.choices).length > 0;
  // A background refresh may update the baseline after a 409. Revoke the
  // old action immediately but keep its explanation visible in the dialog.
  const changedBaseline = draft && draft.baseline !== baseline;
  const failed = (error && !retryChoices) || changedPlan || changedBaseline;
  const merged = result && result.status !== "conflict" ? result : undefined;
  const incomplete = (merged?.status === "ready" && !input) || (!merged && !conflicts.length);
  const busy = disabled || preview.isPending || replace.isPending;
  const apply = () => {
    if (!input || busy || error) return;
    replace.mutate(input, {
      // Per-call callbacks stop when this review unmounts. A slow response
      // must not redirect someone who has already navigated away.
      onSuccess: ({ changeset }) => {
        toast.success("Review replaced", "The new review is pending with no approvals. Nothing was published.");
        navigate(`/changesets/${encodeURIComponent(changeset.id)}`);
      },
    });
  };

  const title = !draft || preview.isPending ? "" : failed ? "Rebase unavailable"
    : merged?.status === "ready" ? "Review the merged result"
    : merged?.status === "already_applied" ? "Changes already active"
    : merged?.status === "resubmit" ? "Submit through normal publication"
    : resolutionProgress(conflicts, draft.choices).manual ? "Manual merge needed"
    : "Resolve overlapping edits";
  useEffect(() => {
    // Returning from a long list of choices should start at the preview,
    // with the replacement button after the checked result.
    if (title) {
      heading.current?.focus({ preventScroll: true });
      heading.current?.scrollIntoView({ block: "nearest" });
    }
  }, [title]);

  return (
    <>
      <button type="button" aria-haspopup="dialog" disabled={disabled} onClick={start}
        className="mt-3 rounded-md bg-accent px-3 py-2 font-semibold text-bg disabled:opacity-50">
        Preview rebase
      </button>
      <Modal
        open={!!draft}
        pendingWrite={replace.isPending}
        onClose={close}
        title={`Rebase review · ${review.service_name}`}
        subtitle="Compare the proposal with the latest contracts. A preview leaves the review unchanged. Replacing it never publishes."
        size="xl"
      >
        {draft && (
          <div className="space-y-3 text-xs leading-relaxed text-t2">
            {preview.isPending ? (
              <p role="status">Checking the merge and affected consumers…</p>
            ) : (
              <>
                <h3 ref={heading} tabIndex={-1} className="text-sm font-semibold text-t1">{title}</h3>
                {error && (
                  <p role="alert" className="rounded-md bg-amber-dim p-3 text-amber">
                    {extractErrorMessage(error)}
                  </p>
                )}
                {changedBaseline && !error && (
                  <p role="alert" className="rounded-md bg-amber-dim p-3 text-amber">
                    The active contract changed while the preview was open. Start a fresh preview to compare the latest version.
                  </p>
                )}
                {changedPlan && !changedBaseline && (
                  <div role="alert" className="rounded-md bg-amber-dim p-3 text-amber">
                    <p>The remaining conflicts changed. Start a fresh preview before choosing again.</p>
                    {result.conflicts?.map((issue) => <p key={issue.interface_name}>{issue.interface_name} · {issue.message}</p>)}
                  </div>
                )}
                {!failed && !merged && conflicts.length > 0 && (
                  <RebaseConflicts
                    conflicts={conflicts}
                    choices={draft.choices}
                    onChoose={(conflict, path, value) => {
                      preview.reset();
                      setDraft(chooseValue(draft, conflict, path, value));
                    }}
                    busy={busy}
                    onPreview={() => preview.mutate(draft)}
                  />
                )}
                {!failed && merged && (
                  <>
                    <p className="text-t1">{merged.summary}</p>
                    {conflicts.length > 0 && (
                      <button type="button" disabled={busy} onClick={() => preview.reset()}
                        className="font-medium text-accent hover:underline disabled:opacity-50">
                        Edit choices
                      </button>
                    )}
                    {merged.status !== "already_applied" && merged.check && (
                      <>
                        <p className="rounded-md bg-accent-dim p-2.5 text-t1">
                          Tessera leaves project files unchanged. Copy the merged specifications back to your repository before the next sync.
                        </p>
                        <RebaseCheck review={review} check={merged.check} />
                      </>
                    )}
                  </>
                )}
                {!failed && incomplete && (
                  <p role="alert" className="text-amber">This preview is incomplete. Try a fresh preview before replacing the review.</p>
                )}
                {(failed || !merged || merged.status === "resubmit") && (
                  <Link className="inline-block text-accent hover:underline" to={`/services/${encodeURIComponent(review.service_id)}`}>
                    Inspect current contracts &rarr;
                  </Link>
                )}
              </>
            )}
            <div className="flex flex-wrap items-center justify-end gap-2 border-t border-line pt-3">
              <button type="button" disabled={replace.isPending} onClick={close}
                className="rounded-md border border-line-strong px-3 py-2 hover:bg-bg-hover disabled:opacity-50">
                Close preview
              </button>
              {!preview.isPending && (failed || incomplete) && (
                <button type="button" onClick={start} disabled={busy}
                  className="rounded-md border border-line-strong px-3 py-2 font-medium text-accent hover:bg-bg-hover disabled:opacity-50">
                  Start fresh preview
                </button>
              )}
              {input && !error && (
                <button type="button" onClick={apply} disabled={busy}
                  className="rounded-md bg-accent px-3 py-2 font-semibold text-bg disabled:opacity-50">
                  {replace.isPending ? "Replacing…" : "Replace review"}
                </button>
              )}
            </div>
          </div>
        )}
      </Modal>
    </>
  );
}
