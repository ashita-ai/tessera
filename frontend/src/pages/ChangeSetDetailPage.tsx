import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Acknowledgment, type ReviewDifference } from "@/lib/api";
import { invalidateContracts } from "@/lib/queryInvalidation";
import { reviewLinks } from "@/lib/reviewLinks";
import { StatusBadge } from "@/components/shared/Badges";
import { ConsumerResponse } from "@/components/diff/ConsumerResponse";
import { ConsumerReviewPage } from "./ConsumerReviewPage";
import { ConsumerMigrationPlan } from "@/components/diff/ConsumerMigrationPlan";
import { InterfaceChangeCard } from "@/components/diff/DiffViewer";
import { ReleaseRecord } from "@/components/diff/ReleaseRecord";
import { ReviewPrompt } from "@/components/diff/ReviewPrompt";
import { ReviewRebase } from "@/components/diff/ReviewRebase";
import { EmptyState, Skeleton } from "@/components/shared/EmptyState";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import {
  extractErrorMessage,
  formatCompact,
  formatTimestamp,
  getTeamColor,
} from "@/lib/utils";

export function ChangeSetDetailPage() {
  const { id } = useParams<{ id: string }>();
  const [search] = useSearchParams();
  const consumers = search.getAll("consumer_id");
  if (id && consumers.length) {
    const consumerId = consumers.length === 1 ? consumers[0] : "";
    return <ConsumerReviewPage key={JSON.stringify([id, consumerId])} id={id} consumerId={consumerId} />;
  }
  return id ? <ChangeSetReview key={id} id={id} /> : null;
}

function ConflictPreview({ details }: { details: ReviewDifference[] }) {
  const rows = details.map(({ kind, name, summary }, index) => (
    <li key={index} className="grid items-start gap-1 py-2 sm:grid-cols-[8rem_minmax(0,1fr)] sm:gap-3">
      <span className="font-medium text-amber">
        {kind === "baseline" ? "Contract updated" : `Consumer ${kind}`}
      </span>
      <div className="space-y-0.5 [overflow-wrap:anywhere]">
        <p className="font-mono text-t1">{name}</p>
        <p className="whitespace-pre-line leading-relaxed text-t2">{summary}</p>
      </div>
    </li>
  ));
  return (
    <div className="mt-3 rounded-md border border-amber/20 bg-bg px-3">
      <ul className="divide-y divide-line">{rows.slice(0, 3)}</ul>
      {rows.length > 3 && (
        <details className="border-t border-line">
          <summary className="cursor-pointer py-2 text-accent">
            {rows.length - 3} more {rows.length === 4 ? "difference" : "differences"}
          </summary>
          <ul className="divide-y divide-line">{rows.slice(3)}</ul>
        </details>
      )}
    </div>
  );
}

function ChangeSetReview({ id }: { id: string }) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const toast = useToast();

  const [confirmWithdrawal, setConfirmWithdrawal] = useState(false);
  const [forceModalOpen, setForceModalOpen] = useState(false);
  const [forceReason, setForceReason] = useState("");
  // Pin the confirmation dialog to what the producer opened. A polling
  // refresh must never substitute a new set of decisions under the button.
  const [reviewedToken, setReviewedToken] = useState("");

  const { data, isLoading, error, refetch } = useQuery({
    queryKey: ["changeset", id],
    queryFn: () => api.getChangeSet(id),
    refetchOnMount: "always",
    refetchOnWindowFocus: "always",
    refetchInterval: (query) => query.state.data?.changeset.status === "pending" ? 15_000 : false,
  });

  // A rejected write may mean another reviewer resolved the proposal first.
  const invalidateReview = () => invalidateContracts(qc);

  const ackMut = useMutation({
    onSettled: invalidateReview,
    mutationFn: (input: Parameters<typeof api.acknowledgeChangeSet>[1]) => api.acknowledgeChangeSet(id, input),
    onSuccess: (res, vars) => {
      if (res.changeset.status === "published") {
        toast.success("All consumers approved — ChangeSet auto-published!");
      } else {
        toast.success(`Acknowledgment recorded (${vars.response})`);
      }
    },
  });

  const finalizeMut = useMutation({
    mutationFn: (token: string) => api.finalizeChangeSet(id, token),
    onSuccess: () => toast.success("Producer confirmed publication"),
    onError: (err) => toast.error("Check the latest review before retrying", extractErrorMessage(err)),
    onSettled: () => {
      setReviewedToken("");
      return invalidateReview();
    },
  });

  const forceMut = useMutation({
    onSettled: invalidateReview,
    mutationFn: (reason: string) => api.forcePublishChangeSet(id, { reason }),
    onSuccess: () => {
      toast.info("ChangeSet force-published", "Audit event recorded with override reason.");
      setForceReason("");
      setForceModalOpen(false);
    },
    onError: (err) => toast.error("Force publish failed", extractErrorMessage(err)),
  });

  const withdrawMut = useMutation({
    onSettled: invalidateReview,
    mutationFn: () => api.withdrawChangeSet(id),
    onSuccess: () => {
      setConfirmWithdrawal(false);
      toast.info("ChangeSet withdrawn");
    },
    onError: (err) => toast.error("Withdraw failed", extractErrorMessage(err)),
  });

  const refreshMut = useMutation({
    onSettled: invalidateReview,
    mutationFn: () => api.refreshChangeSet(id),
    onSuccess: ({ changeset }) => {
      toast.success("Review refreshed", "The new proposal is pending. All approvals have been reset.");
      navigate(`/changesets/${encodeURIComponent(changeset.id)}`);
    },
    onError: (err) => toast.error("Failed to refresh review", extractErrorMessage(err)),
  });

  const ackByConsumer = useMemo(() => {
    const map = new Map<string, Acknowledgment>();
    for (const a of data?.acknowledgments ?? []) {
      map.set(a.consumer_service_id, a);
    }
    return map;
  }, [data]);

  const busy = !!error || ackMut.isPending || forceMut.isPending || withdrawMut.isPending || refreshMut.isPending || finalizeMut.isPending;
  const status = data?.changeset.status;
  const previousStatus = useRef(status);
  useEffect(() => {
    // A CLI or teammate can resolve the review while this tab watches it.
    // Local actions already refresh these views through onSettled.
    if (!busy && previousStatus.current === "pending" && status && status !== "pending") {
      invalidateContracts(qc, id);
    }
    previousStatus.current = status;
  }, [busy, status, qc, id]);

  if (isLoading) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-28 w-full rounded-xl" />
        <Skeleton className="h-64 w-full rounded-xl" />
      </div>
    );
  }

  if (!data) {
    return (
      <EmptyState
        title="Unable to load ChangeSet"
        description={error ? extractErrorMessage(error) : "Could not load this ChangeSet."}
        action={
          <Link to="/changesets" className="rounded-md bg-accent px-3.5 py-1.5 text-xs font-semibold text-bg">
            Back to ChangeSets
          </Link>
        }
      />
    );
  }

  const { changeset: cs, conflict } = data;
  const affected = cs.affected_services ?? [];
  const blockingAffected = affected.filter((a) => a.blocking);
  const votes = blockingAffected.map((a) => ackByConsumer.get(a.service_id)?.response);
  const approvedCount = votes.filter((v) => v === "approved" || v === "ready").length;
  const held = votes.includes("ready");
  const { previous, replacement, isPending } = reviewLinks(data);
  const coverageGaps = isPending ? data.coverage_gaps ?? [] : [];

  const canReview = isPending && !conflict;
  const token = canReview && !coverageGaps.length && held && approvedCount === votes.length &&
    data.next_action?.kind === "finalize" ? data.next_action.finalization_token : undefined;

  const handleForceSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (!canReview || busy || !forceReason.trim()) return;
    forceMut.mutate(forceReason.trim());
  };

  return (
    <div className="space-y-5 animate-enter [overflow-wrap:anywhere]">
      {error && (
        <div role="alert" className="rounded-lg bg-amber-dim p-3 text-xs text-amber">
          Showing the previous review. Refresh failed. {extractErrorMessage(error)}{" "}
          <button type="button" className="text-accent hover:underline" onClick={() => void refetch()}>Retry</button>
        </div>
      )}
      {replacement && (
        <section aria-label="Replacement review"
          className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-line-strong bg-accent-dim p-4 text-xs">
          <div role="status" className="space-y-1">
            <p className="text-sm font-semibold text-t1">This review was replaced</p>
            <p className="text-t2">Responses below belong to the earlier proposal. Approvals did not carry over.</p>
          </div>
          <Link to={replacement} className="rounded-md bg-accent px-3 py-2 font-semibold text-bg hover:opacity-90">
            Open replacement review
          </Link>
        </section>
      )}
      {/* Header Card */}
      <div className="rounded-xl border border-line bg-bg-raised p-5">
        <div className="flex flex-wrap items-center gap-2 font-mono text-[11px] text-t3">
          <Link to="/changesets" className="hover:text-accent">
            ChangeSets
          </Link>
          <span>/</span>
          <span className="text-t2">{cs.id.slice(0, 8)}</span>
        </div>

        <div className="mt-3 flex flex-wrap items-start justify-between gap-4">
          <div className="min-w-0 space-y-2">
            <div className="flex flex-wrap items-center gap-2.5">
              <StatusBadge status={cs.status} />
              <Link
                to={`/services/${cs.service_id}`}
                className="font-mono text-xs font-semibold text-accent hover:underline"
              >
                {cs.service_name}
              </Link>
              {cs.source_ref && (
                <span className="break-all rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10.5px] text-t2">
                  {cs.source_ref}
                </span>
              )}
              {cs.commit_sha && cs.commit_sha !== cs.source_ref && (
                <span className="break-all font-mono text-[11px] text-t2" title={cs.commit_sha}>
                  Commit {cs.commit_sha.slice(0, 12)}
                </span>
              )}
              <span className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] uppercase text-t3">
                {cs.change_type}
              </span>
            </div>

            <h1 className="text-lg font-semibold text-t1">{cs.title}</h1>
            {cs.description && <p className="max-w-3xl text-xs text-t2">{cs.description}</p>}

            <div className="flex flex-wrap items-center gap-4 pt-1 font-mono text-[11px] text-t3">
              <span>Proposed by {cs.proposed_by_actor || "ci"}</span>
              <span>Created {formatTimestamp(cs.created_at)}</span>
              {(isPending ? blockingAffected.length : affected.length) > 0 && (
                <button
                  type="button"
                  className="text-left text-accent hover:underline xl:hidden"
                  onClick={() => {
                    const review = document.getElementById("consumer-review");
                    review?.focus({ preventScroll: true });
                    review?.scrollIntoView({ block: "start" });
                  }}
                >
                  {isPending ? `Migration plans · ${approvedCount}/${blockingAffected.length} approved ↓` : "Consumer history ↓"}
                </button>
              )}
              {previous && (
                <Link className="text-accent hover:underline" to={previous}>Open previous review</Link>
              )}
              <Link className="text-accent hover:underline" to={`/audit?entity_id=${encodeURIComponent(cs.id)}`}>
                Review history
              </Link>
              {cs.resolved_at && <span>Resolved {formatTimestamp(cs.resolved_at)}</span>}
            </div>

            {cs.force_published && (
              <div className="mt-2 inline-flex items-center gap-2 rounded-lg border border-red/30 bg-red-dim px-3 py-1.5 text-xs text-red">
                <span className="font-mono text-[10px] font-semibold uppercase">Force Published</span>
                <span>{cs.force_reason}</span>
              </div>
            )}
          </div>

          {isPending && (
            <div className="flex shrink-0 items-center gap-2">
              <button
                type="button"
                onClick={() => setConfirmWithdrawal(true)}
                disabled={busy}
                className="rounded-md border border-line-strong bg-bg px-3 py-1.5 text-xs font-medium text-t2 transition-colors hover:bg-bg-hover hover:text-t1"
              >
                Withdraw
              </button>
              <button
                type="button"
                disabled={busy || !canReview}
                onClick={() => setForceModalOpen(true)}
                className="rounded-md border border-red/40 bg-red-dim px-3 py-1.5 text-xs font-semibold text-red transition-colors hover:bg-red/20 disabled:cursor-not-allowed disabled:opacity-40"
              >
                Force Publish
              </button>
            </div>
          )}
        </div>
      </div>

      {canReview && !coverageGaps.length && data.next_action && (
        <ReviewPrompt action={data.next_action}>
          {token && <button type="button" disabled={busy} onClick={() => setReviewedToken(token)}
            className="rounded-md bg-accent px-3.5 py-2 text-xs font-semibold text-bg hover:opacity-90 disabled:opacity-40">
            Review publication
          </button>}
        </ReviewPrompt>
      )}

      {isPending && conflict && (
        <section className="rounded-lg border border-amber/40 bg-amber-dim p-4 text-xs">
          <div role="alert">
            <h2 className="font-semibold text-amber">Review paused</h2>
            <p className="mt-1 text-t1">{conflict.message}</p>
          </div>
          {!!conflict.details?.length && <ConflictPreview details={conflict.details} />}
          {conflict.code === "CHANGESET_STALE" && (
            <div>
              <ReviewRebase review={cs} baseline={JSON.stringify(conflict)} disabled={busy} />
            </div>
          )}
          {conflict.code === "CHANGESET_IMPACT_CHANGED" && (
            <div className="mt-2 space-y-2">
              <p className="max-w-3xl leading-relaxed text-t2">
                Refreshing rechecks which consumers need to review this change. It withdraws this proposal
                and opens a new pending review. Approvals reset and nothing is published.
              </p>
              <button
                type="button"
                disabled={busy}
                onClick={() => refreshMut.mutate()}
                className="rounded-md bg-accent px-3 py-1.5 font-semibold text-bg hover:opacity-90 disabled:opacity-40"
              >
                {refreshMut.isPending ? "Refreshing…" : "Refresh review"}
              </button>
            </div>
          )}
          <Link className="mt-2 inline-block text-accent hover:underline" to={`/services/${cs.service_id}`}>
            Inspect current contracts &rarr;
          </Link>
        </section>
      )}

      {coverageGaps.length > 0 && (
        <section role="alert" className="space-y-2 rounded-lg border border-amber/40 bg-amber-dim p-4 text-xs leading-relaxed">
          <h2 className="font-semibold text-amber">Traffic from unidentified callers</h2>
          <p className="text-t1">
            Tessera observed calls to these operations. Publication waits for caller identification,
            even after every known consumer approves.
          </p>
          <ul className="flex flex-wrap gap-1.5">
            {coverageGaps.map((op) => (
              <li key={op} className="rounded border border-amber/20 bg-bg px-2 py-1 font-mono text-[11px] text-t1">{op}</li>
            ))}
          </ul>
          {canReview && (
            <p className="max-w-3xl text-t2">
              Register the dependency from the{" "}
              <Link to="/services" className="text-accent hover:underline">calling service</Link>, then return here.
              Refresh the review if the impact changes. Otherwise, approve again once the caller is identified.
              An administrator can force publish after verifying the risk and recording a reason.
            </p>
          )}
        </section>
      )}

      {/* Main Layout: Diff Viewer + Downstream Acknowledgments */}
      <ReleaseRecord
        key={data.publication_receipt?.id ?? data.proposal_receipt?.id}
        review={cs.id}
        proposal={data.proposal_receipt}
        publication={data.publication_receipt}
      />
      <div className="grid gap-5 xl:grid-cols-[minmax(0,1fr)_390px]">
        {/* Protocol-Native Diff Viewer */}
        <div className="space-y-4">
          <div className="flex items-center justify-between">
            <h2 className="text-xs font-semibold uppercase tracking-wider text-t2">
              Protocol-Native Contract Diffs ({cs.changes?.length ?? 0})
            </h2>
          </div>
          {(cs.changes ?? []).map((change, i) => (
            <InterfaceChangeCard key={`${change.interface_name}-${i}`} change={change} />
          ))}
        </div>

        {/* Downstream Consumer Acknowledgments */}
        <div id="consumer-review" tabIndex={-1} aria-label={isPending ? "Consumer review" : "Consumer history"}
          role="region" className="space-y-3 rounded-xl focus-visible:outline-accent">
          <div className="rounded-xl border border-line bg-bg-raised p-4">
            <div className="flex items-center justify-between gap-2">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
                {isPending ? "Consumer Acknowledgments" : "Consumer history"}
              </h2>
              {isPending && blockingAffected.length > 0 && (
                <span className="font-mono text-[11px] text-t2">
                  {approvedCount} / {blockingAffected.length} approved
                </span>
              )}
            </div>

            {!isPending ? (
              <p className="mt-2 text-xs leading-relaxed text-t2">
                {affected.length ? "These records show the impact and responses when this review closed."
                  : "No affected consumers were listed for this review."}
              </p>
            ) : blockingAffected.length > 0 ? (
              <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-bg-surface">
                <div
                  className="h-full rounded-full bg-accent transition-all duration-300"
                  style={{ width: `${Math.round((approvedCount / blockingAffected.length) * 100)}%` }}
                />
              </div>
            ) : coverageGaps.length > 0 ? (
              <p className="mt-3 text-xs text-t2">No consumers identified for this review yet.</p>
            ) : (
              <div className="mt-3 space-y-2 rounded-lg border border-amber/30 bg-amber-dim p-3 text-xs leading-relaxed text-t2">
                <p className="font-semibold text-amber">Caller coverage unknown</p>
                <p>Tessera had no blocking consumer to ask when this review opened.</p>
                {canReview && (
                  <>
                    <p>
                      To identify callers,{" "}
                      <Link to="/discovery#otlp" className="text-accent hover:underline">connect traces</Link>{" "}
                      or register a dependency from the{" "}
                      <Link to="/services" className="text-accent hover:underline">calling service</Link>.
                      Return here and refresh the review when Tessera finds affected callers.
                    </p>
                    <p>
                      If you have verified the impact independently, an administrator can use Force Publish
                      and record a reason in the audit log.
                    </p>
                  </>
                )}
              </div>
            )}

            {canReview && blockingAffected.length > 0 && (
              <p className="mt-3 text-xs leading-relaxed text-t2">
                {coverageGaps.length > 0
                  ? "Approvals are recorded while publication waits."
                  : held
                    ? "A consumer asked the producer to confirm publication. The review stays open until the producer confirms or the responses change."
                  : approvedCount === blockingAffected.length
                    ? "All required approvals are recorded. Confirm release readiness with the producer. A renewed approval publishes the change."
                    : "The last approval publishes all changes immediately."}{" "}
                {data.supports_ready && "Choose Ready to consent and leave publication to the producer. "}
                Use Migrating for work in progress or Block to explain what needs to change.
              </p>
            )}

            {affected.length > 0 && (
              <div className="mt-4 space-y-3">
                {affected.map((svc) => {
                  const ack = ackByConsumer.get(svc.service_id);
                  const currentResp = ack?.response;
                  const hasImpact = !!(svc.reason || svc.affected_operations?.length || svc.migration_steps?.length);

                  return (
                    <div
                      key={svc.service_id}
                      className="rounded-lg border border-line bg-bg p-3.5"
                    >
                      <div className="flex flex-wrap items-start justify-between gap-2">
                        <div className="min-w-0">
                          <div className="flex items-center gap-2">
                            <span
                              className="h-2 w-2 shrink-0 rounded-full"
                              style={{
                                backgroundColor: getTeamColor(svc.owner_team_id || svc.owner_team_name),
                              }}
                            />
                            <Link
                              to={`/services/${svc.service_id}`}
                              className="font-mono text-xs font-semibold text-t1 hover:text-accent"
                            >
                              {svc.service_name}
                            </Link>
                          </div>
                          <p className="mt-0.5 text-[11px] text-t3">
                            {svc.owner_team_name || "Unassigned"} &middot;{" "}
                            <span className="font-mono text-t2">
                              {formatCompact(svc.observed_calls)} calls
                            </span>
                          </p>
                        </div>

                        {currentResp ? (
                          <StatusBadge status={currentResp} />
                        ) : !isPending ? (
                          <span className="text-[11px] text-t3">No response recorded</span>
                        ) : (
                          <span className="rounded border border-amber/30 bg-amber-dim px-2 py-0.5 font-mono text-[10px] uppercase text-amber">
                            awaiting
                          </span>
                        )}
                      </div>

                      {isPending ? (
                        <ConsumerMigrationPlan change={cs} consumer={svc} canShare={canReview} />
                      ) : hasImpact && (
                        <details className="mt-2 text-xs">
                          <summary className="cursor-pointer py-1 text-accent">Original consumer impact</summary>
                          <ConsumerMigrationPlan change={cs} consumer={svc} canShare={false} />
                        </details>
                      )}

                      <ConsumerResponse
                        reviewId={id}
                        consumerId={svc.service_id}
                        name={svc.service_name}
                        saved={ack}
                        signedKeys={[...new Set((svc.requirements ?? []).flatMap((rule) => rule.verification_key ? [rule.verification_key] : []))]}
                        canRespond={canReview}
                        offerReady={!!data.supports_ready && svc.blocking}
                        busy={busy}
                        refreshFailed={!!error}
                        retry={() => void refetch()}
                        respond={async (input) => (await ackMut.mutateAsync(input)).acknowledgment_id}
                      />
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        </div>
      </div>

      <Modal
        open={!!reviewedToken}
        pendingWrite={finalizeMut.isPending}
        onClose={() => setReviewedToken("")}
        title="Publish these contracts?"
        subtitle="This publishes every interface listed below and records the producer decision. It does not deploy the service."
      >
        {reviewedToken === token ? (
          <div className="space-y-3 text-xs text-t2 [overflow-wrap:anywhere]">
            <p className="text-sm font-semibold text-t1">{cs.service_name} · {cs.title}</p>
            {cs.commit_sha && <p>Commit <code>{cs.commit_sha}</code></p>}
            <ul className="space-y-1 rounded-lg bg-bg p-3">
              {cs.changes.map((change) => <li key={change.interface_name}>
                {change.interface_name} · {change.current_version ?? "new"} → {change.proposed_version}
              </li>)}
            </ul>
            <ul className="space-y-1">
              {blockingAffected.map((service) => <li key={service.service_id}>
                <strong>{service.service_name}</strong> · {ackByConsumer.get(service.service_id)?.response}
              </li>)}
            </ul>
            <p>Review <code>{reviewedToken.slice(0, 12)}</code> · Requires the producer team</p>
          </div>
        ) : <p role="alert" className="text-sm text-amber">This review changed. Close the dialog and inspect the latest responses.</p>}
        <div className="mt-4 flex flex-wrap justify-end gap-2 text-xs">
          <button type="button" disabled={finalizeMut.isPending} onClick={() => setReviewedToken("")}
            className="rounded-md border border-line px-3 py-2 text-t2 disabled:opacity-40">Cancel</button>
          <button type="button" disabled={busy || !reviewedToken || reviewedToken !== token}
            onClick={() => finalizeMut.mutate(reviewedToken)}
            className="rounded-md bg-accent px-3 py-2 font-semibold text-bg disabled:opacity-40">
            Confirm publication
          </button>
        </div>
      </Modal>

      <Modal
        open={isPending && confirmWithdrawal}
        pendingWrite={withdrawMut.isPending}
        onClose={() => setConfirmWithdrawal(false)}
        title="Withdraw this ChangeSet?"
        subtitle="This closes the review without publishing. Responses stay in the audit history. A new submission needs fresh approvals."
        size="sm"
      >
        <p className="break-words text-sm font-medium text-t1">{cs.title}</p>
        <div className="mt-4 flex justify-end gap-2 text-xs">
          <button type="button" disabled={withdrawMut.isPending}
            className="rounded-md border border-line px-3 py-1.5 text-t2 disabled:opacity-40" onClick={() => setConfirmWithdrawal(false)}>
            Cancel
          </button>
          <button
            type="button"
            disabled={busy}
            className="rounded-md bg-red px-3 py-1.5 font-semibold text-bg disabled:opacity-50"
            onClick={() => withdrawMut.mutate()}
          >
            {withdrawMut.isPending ? "Withdrawing…" : "Confirm withdrawal"}
          </button>
        </div>
      </Modal>

      {/* Force Publish Modal */}
      <Modal
        open={canReview && forceModalOpen}
        pendingWrite={forceMut.isPending}
        onClose={() => setForceModalOpen(false)}
        title="Force Publish Breaking ChangeSet"
        subtitle="Bypass remaining downstream acknowledgments. Reason is permanently recorded in the audit log."
        size="sm"
      >
        <form onSubmit={handleForceSubmit} className="space-y-3">
          <div>
            <label htmlFor="override-reason" className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Override Reason *
            </label>
            <textarea
              id="override-reason"
              rows={3}
              disabled={forceMut.isPending}
              value={forceReason}
              onChange={(e) => setForceReason(e.target.value)}
              placeholder="Emergency security patch — downstream teams notified in #incidents"
              className="w-full rounded-md border border-line bg-bg px-3 py-2 text-xs text-t1 placeholder:text-t3"
              required
            />
          </div>
          <div className="flex justify-end gap-2 border-t border-line pt-3">
            <button
              type="button"
              onClick={() => setForceModalOpen(false)}
              disabled={forceMut.isPending}
              className="rounded-md border border-line px-3 py-1.5 text-xs text-t2 hover:bg-bg-hover disabled:opacity-40"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={!forceReason.trim() || busy}
              className="rounded-md bg-red px-4 py-1.5 text-xs font-semibold text-bg disabled:opacity-50"
            >
              {forceMut.isPending ? "Publishing..." : "Confirm Force Publish"}
            </button>
          </div>
        </form>
      </Modal>
    </div>
  );
}
