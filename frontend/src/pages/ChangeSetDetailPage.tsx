import { useMemo, useState, type FormEvent } from "react";
import { Link, useParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type AckResponse, type Acknowledgment } from "@/lib/api";
import { StatusBadge } from "@/components/shared/Badges";
import { InterfaceChangeCard } from "@/components/diff/DiffViewer";
import { EmptyState, Skeleton } from "@/components/shared/EmptyState";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import {
  cn,
  extractErrorMessage,
  formatCompact,
  formatDate,
  formatTimestamp,
  getTeamColor,
} from "@/lib/utils";

export function ChangeSetDetailPage() {
  const { id } = useParams<{ id: string }>();
  const qc = useQueryClient();
  const toast = useToast();

  const [forceModalOpen, setForceModalOpen] = useState(false);
  const [forceReason, setForceReason] = useState("");
  const [ackNotes, setAckNotes] = useState<Record<string, string>>({});

  const { data, isLoading, error } = useQuery({
    queryKey: ["changeset", id],
    queryFn: () => api.getChangeSet(id!),
    enabled: Boolean(id),
  });

  const ackMut = useMutation({
    mutationFn: (vars: { consumerServiceId: string; response: AckResponse; notes?: string }) =>
      api.acknowledgeChangeSet(id!, {
        consumer_service_id: vars.consumerServiceId,
        response: vars.response,
        notes: vars.notes,
      }),
    onSuccess: (res, vars) => {
      qc.invalidateQueries({ queryKey: ["changeset", id] });
      qc.invalidateQueries({ queryKey: ["changesets"] });
      qc.invalidateQueries({ queryKey: ["topology"] });
      qc.invalidateQueries({ queryKey: ["stats"] });
      if (res.changeset.status === "published") {
        toast.success("All consumers approved — ChangeSet auto-published!");
      } else {
        toast.success(`Acknowledgment recorded (${vars.response})`);
      }
    },
    onError: (err) => toast.error("Failed to record acknowledgment", extractErrorMessage(err)),
  });

  const forceMut = useMutation({
    mutationFn: (reason: string) => api.forcePublishChangeSet(id!, { reason }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["changeset", id] });
      qc.invalidateQueries({ queryKey: ["changesets"] });
      qc.invalidateQueries({ queryKey: ["topology"] });
      qc.invalidateQueries({ queryKey: ["stats"] });
      toast.info("ChangeSet force-published", "Audit event recorded with override reason.");
      setForceReason("");
      setForceModalOpen(false);
    },
    onError: (err) => toast.error("Force publish failed", extractErrorMessage(err)),
  });

  const withdrawMut = useMutation({
    mutationFn: () => api.withdrawChangeSet(id!),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["changeset", id] });
      qc.invalidateQueries({ queryKey: ["changesets"] });
      qc.invalidateQueries({ queryKey: ["topology"] });
      qc.invalidateQueries({ queryKey: ["stats"] });
      toast.info("ChangeSet withdrawn");
    },
    onError: (err) => toast.error("Withdraw failed", extractErrorMessage(err)),
  });

  const ackByConsumer = useMemo(() => {
    const map = new Map<string, Acknowledgment>();
    for (const a of data?.acknowledgments ?? []) {
      map.set(a.consumer_service_id, a);
    }
    return map;
  }, [data]);

  if (isLoading) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-28 w-full rounded-xl" />
        <Skeleton className="h-64 w-full rounded-xl" />
      </div>
    );
  }

  if (error || !data) {
    return (
      <EmptyState
        title="ChangeSet not found"
        description={error ? extractErrorMessage(error) : "Could not load this ChangeSet."}
        action={
          <Link to="/changesets" className="rounded-md bg-accent px-3.5 py-1.5 text-xs font-semibold text-bg">
            Back to ChangeSets
          </Link>
        }
      />
    );
  }

  const { changeset: cs } = data;
  const affected = cs.affected_services ?? [];
  const blockingAffected = affected.filter((a) => a.blocking);
  const approvedCount = blockingAffected.filter(
    (a) => ackByConsumer.get(a.service_id)?.response === "approved",
  ).length;
  const isPending = cs.status === "pending";

  const handleForceSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (!forceReason.trim()) return;
    forceMut.mutate(forceReason.trim());
  };

  return (
    <div className="space-y-5 animate-enter">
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
                <span className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10.5px] text-t2">
                  {cs.source_ref}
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
                onClick={() => withdrawMut.mutate()}
                disabled={withdrawMut.isPending}
                className="rounded-md border border-line-strong bg-bg px-3 py-1.5 text-xs font-medium text-t2 transition-colors hover:bg-bg-hover hover:text-t1"
              >
                Withdraw
              </button>
              <button
                type="button"
                onClick={() => setForceModalOpen(true)}
                className="rounded-md border border-red/40 bg-red-dim px-3 py-1.5 text-xs font-semibold text-red transition-colors hover:bg-red/20"
              >
                Force Publish
              </button>
            </div>
          )}
        </div>
      </div>

      {/* Main Layout: Diff Viewer + Downstream Acknowledgments */}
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
        <div className="space-y-3">
          <div className="rounded-xl border border-line bg-bg-raised p-4">
            <div className="flex items-center justify-between gap-2">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
                Consumer Acknowledgments
              </h2>
              <span className="font-mono text-[11px] text-t2">
                {approvedCount} / {blockingAffected.length} approved
              </span>
            </div>

            <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-bg-surface">
              <div
                className="h-full rounded-full bg-accent transition-all duration-300"
                style={{
                  width: `${
                    blockingAffected.length > 0
                      ? Math.round((approvedCount / blockingAffected.length) * 100)
                      : 100
                  }%`,
                }}
              />
            </div>

            {affected.length === 0 ? (
              <p className="py-6 text-center text-xs text-t3">No downstream services impacted.</p>
            ) : (
              <div className="mt-4 space-y-3">
                {affected.map((svc) => {
                  const ack = ackByConsumer.get(svc.service_id);
                  const currentResp = ack?.response;

                  return (
                    <div
                      key={svc.service_id}
                      className="rounded-lg border border-line bg-bg p-3.5"
                    >
                      <div className="flex items-start justify-between gap-2">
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
                              className="truncate font-mono text-xs font-semibold text-t1 hover:text-accent"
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
                        ) : (
                          <span className="rounded border border-amber/30 bg-amber-dim px-2 py-0.5 font-mono text-[10px] uppercase text-amber">
                            awaiting
                          </span>
                        )}
                      </div>

                      {(svc.affected_operations?.length ?? 0) > 0 && (
                        <div className="mt-2 flex flex-wrap gap-1">
                          {svc.affected_operations.map((op) => (
                            <span
                              key={op}
                              className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t2"
                            >
                              {op}
                            </span>
                          ))}
                        </div>
                      )}

                      {ack && (
                        <div className="mt-2 rounded bg-bg-raised px-2.5 py-1.5 text-[11px] text-t2">
                          <span className="font-mono text-[10px] text-t3">
                            {ack.actor || "reviewer"} &middot; {formatDate(ack.responded_at)}
                          </span>
                          {ack.notes && <p className="mt-0.5 text-t2">{ack.notes}</p>}
                        </div>
                      )}

                      {isPending && (
                        <div className="mt-3 space-y-2 border-t border-line/70 pt-2.5">
                          <input
                            type="text"
                            value={ackNotes[svc.service_id] ?? ""}
                            onChange={(e) =>
                              setAckNotes((prev) => ({ ...prev, [svc.service_id]: e.target.value }))
                            }
                            placeholder="Optional notes or migration plan..."
                            className="w-full rounded border border-line bg-bg-raised px-2.5 py-1 text-[11px] text-t1 placeholder:text-t3"
                          />
                          <div className="grid grid-cols-3 gap-1.5">
                            {(
                              [
                                { resp: "approved", label: "Approve", activeClass: "border-green/40 bg-green/15 text-green" },
                                { resp: "migrating", label: "Migrating", activeClass: "border-amber/40 bg-amber-dim text-amber" },
                                { resp: "blocked", label: "Block", activeClass: "border-red/40 bg-red-dim text-red" },
                              ] as const
                            ).map((btn) => (
                              <button
                                key={btn.resp}
                                type="button"
                                disabled={ackMut.isPending}
                                onClick={() =>
                                  ackMut.mutate({
                                    consumerServiceId: svc.service_id,
                                    response: btn.resp,
                                    notes: ackNotes[svc.service_id]?.trim() || undefined,
                                  })
                                }
                                className={cn(
                                  "rounded border px-2 py-1 font-mono text-[10.5px] font-medium transition-colors",
                                  currentResp === btn.resp
                                    ? btn.activeClass
                                    : "border-line bg-bg-raised text-t2 hover:border-line-strong hover:text-t1",
                                )}
                              >
                                {btn.label}
                              </button>
                            ))}
                          </div>
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        </div>
      </div>

      {/* Force Publish Modal */}
      <Modal
        open={forceModalOpen}
        onClose={() => setForceModalOpen(false)}
        title="Force Publish Breaking ChangeSet"
        subtitle="Bypass remaining downstream acknowledgments. Reason is permanently recorded in the audit log."
        size="sm"
      >
        <form onSubmit={handleForceSubmit} className="space-y-3">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Override Reason *
            </label>
            <textarea
              rows={3}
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
              className="rounded-md border border-line px-3 py-1.5 text-xs text-t2 hover:bg-bg-hover"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={!forceReason.trim() || forceMut.isPending}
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
