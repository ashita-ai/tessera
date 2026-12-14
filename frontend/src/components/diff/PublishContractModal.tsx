import { useMemo, useState, type ChangeEvent } from "react";
import { useNavigate } from "react-router-dom";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, type CompatibilityMode, type Protocol, type ServiceInterface } from "@/lib/api";
import { invalidateContracts } from "@/lib/queryInvalidation";
import { contractDraft, toSubmission, type ContractDraft } from "@/lib/contractDraft";
import { PROTOCOL_SAMPLES } from "@/lib/samples";
import { cn, extractErrorMessage, formatCompact } from "@/lib/utils";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import { DiffChangeList } from "./DiffViewer";

export function PublishContractModal({
  onClose,
  serviceId,
  serviceName,
  existingInterfaces,
}: {
  onClose: () => void;
  serviceId: string;
  serviceName: string;
  existingInterfaces: ServiceInterface[];
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();

  const [selectedId, setSelectedId] = useState(existingInterfaces[0]?.id ?? "");
  const [drafts, setDrafts] = useState<Record<string, ContractDraft>>({});
  const [title, setTitle] = useState("");
  const [sourceRef, setSourceRef] = useState("");
  const selected = existingInterfaces.find((iface) => iface.id === selectedId);
  const baseline = useMemo(() => contractDraft(selected), [selected]);
  const draft = drafts[selectedId] ?? baseline;
  const update = (changes: Partial<ContractDraft>) => {
    setDrafts((prev) => ({
      ...prev,
      [selectedId]: { ...(prev[selectedId] ?? draft), ...changes },
    }));
  };

  const submission = useMemo(() => toSubmission(draft), [draft]);
  const duplicateName = !selectedId && existingInterfaces.some((iface) => iface.name === submission.interface_name);
  const payload = {
    title: title.trim() || `Update ${submission.interface_name} (${submission.protocol})`,
    source_ref: sourceRef.trim() || undefined,
    actor: "web-ui",
    actor_type: "human",
    interfaces: [submission],
  };

  const checkMut = useMutation({
    mutationFn: (input: typeof payload) => api.checkService(serviceId, input),
  });
  // A slow check must never label an edited draft as safe.
  const currentCheck = checkMut.variables?.interfaces[0] === submission;
  const checkResult = currentCheck ? checkMut.data : undefined;
  const initial = !!checkResult?.missing_baselines?.length;
  const breaking = checkResult?.changes.some((change) => change.diff.is_breaking);

  const publishMut = useMutation({
    mutationFn: (input: typeof payload) => api.publishService(serviceId, input),
    onSuccess: (res) => {
      invalidateContracts(qc);
      if (res.changeset) {
        toast.info(res.action === "proposal_existing" ? "Already awaiting review" : "Breaking ChangeSet opened", res.summary);
        onClose();
        navigate(`/changesets/${res.changeset.id}`);
      } else {
        toast.success(res.action === "no_change" ? "No changes to publish" : "Contract published", res.summary);
        onClose();
      }
    },
    onError: (err) => toast.error("Publish failed", extractErrorMessage(err)),
  });

  const busy = publishMut.isPending || checkMut.isPending;
  const valid = Boolean(submission.interface_name && draft.spec.trim() && !duplicateName);

  const handleFileUpload = async (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) return;
    const ext = file.name.split(".").pop()?.toLowerCase();
    const protocol = ext === "proto" ? "grpc" : ext === "graphql" || ext === "gql" ? "graphql" : "openapi";
    if (selected && protocol !== selected.protocol) {
      toast.error(`Choose a ${protocol} interface for this file.`);
      return;
    }
    try {
      update({ protocol, spec: await file.text() });
    } catch (err) {
      toast.error("Could not read contract", extractErrorMessage(err));
    }
  };

  const loadSample = (protocol: "openapi" | "grpc" | "graphql") => {
    update({ protocol, spec: PROTOCOL_SAMPLES[protocol].newSpec, name: draft.name || `${protocol}-api` });
  };

  return (
    <Modal
      open
      onClose={onClose}
      title={`Publish Contract — ${serviceName}`}
      subtitle="Run a dry-run compatibility & blast-radius check before publishing or opening a breaking ChangeSet."
      size="xl"
    >
      <div className="space-y-4">
        {existingInterfaces.length > 0 && (
          <label className="block text-xs text-t2">
            Contract to update
            <select
              value={selectedId}
              onChange={(e) => setSelectedId(e.target.value)}
              className="mt-1 w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            >
              {existingInterfaces.map((iface) => (
                <option key={iface.id} value={iface.id}>
                  {iface.name} · {iface.protocol} · {iface.active_contract?.version ?? "unpublished"}
                </option>
              ))}
              <option value="">Create a new interface</option>
            </select>
          </label>
        )}
        <div className="grid gap-3 sm:grid-cols-3">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Interface name
            </label>
            <input
              value={draft.name}
              disabled={Boolean(selected)}
              aria-label="Interface name"
              onChange={(e) => update({ name: e.target.value })}
              placeholder="http-api"
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            />
            {duplicateName && <p className="mt-1 text-xs text-amber">Select this interface above to update it.</p>}
          </div>

          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Protocol
            </label>
            <select
              disabled={Boolean(selected)}
              value={draft.protocol}
              onChange={(e) => update({ protocol: e.target.value as Protocol })}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            >
              <option value="openapi">openapi</option>
              <option value="grpc">grpc</option>
              <option value="graphql">graphql</option>
            </select>
          </div>

          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Compatibility Mode
            </label>
            <select
              value={draft.mode}
              onChange={(e) => update({ mode: e.target.value as CompatibilityMode })}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            >
              <option value="backward">backward</option>
              <option value="forward">forward</option>
              <option value="full">full</option>
              <option value="none">none</option>
            </select>
          </div>
        </div>

        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Change Title
            </label>
            <input
              type="text"
              value={title}
              onChange={(e) => setTitle(e.target.value)}
              placeholder="Add idempotency_key header to POST /orders"
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 text-xs text-t1"
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Source Ref (PR / Commit)
            </label>
            <input
              type="text"
              value={sourceRef}
              onChange={(e) => setSourceRef(e.target.value)}
              placeholder="PR #482 or main@a1b2c3d"
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            />
          </div>
        </div>

        {/* Spec Input Toolbar */}
        <div>
          <div className="mb-1.5 flex flex-wrap items-center justify-between gap-2">
            <label className="text-[11px] font-medium uppercase tracking-wider text-t3">
              Contract Specification *
            </label>
            <div className="flex flex-wrap items-center gap-1.5">
              <button
                type="button"
                disabled={!!selected && selected.protocol !== "openapi"}
                onClick={() => loadSample("openapi")}
                className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] text-t2 hover:text-accent disabled:hidden"
              >
                Sample OpenAPI
              </button>
              <button
                type="button"
                disabled={!!selected && selected.protocol !== "grpc"}
                onClick={() => loadSample("grpc")}
                className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] text-t2 hover:text-accent disabled:hidden"
              >
                Sample gRPC
              </button>
              <button
                type="button"
                disabled={!!selected && selected.protocol !== "graphql"}
                onClick={() => loadSample("graphql")}
                className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] text-t2 hover:text-accent disabled:hidden"
              >
                Sample GraphQL
              </button>
              <label className="cursor-pointer rounded border border-line-strong bg-bg-surface px-2 py-0.5 font-mono text-[10px] text-t1 hover:border-accent/50">
                Upload File
                <input
                  type="file"
                  accept=".yaml,.yml,.json,.proto,.graphql,.gql"
                  onChange={handleFileUpload}
                  className="hidden"
                />
              </label>
            </div>
          </div>
          <textarea
            rows={10}
            value={draft.spec}
            aria-label="Contract specification"
            onChange={(e) => update({ spec: e.target.value })}
            placeholder="Paste OpenAPI YAML/JSON, Protobuf .proto, or GraphQL SDL here..."
            className="w-full rounded-lg border border-line bg-bg p-3 font-mono text-[11.5px] leading-relaxed text-t1 placeholder:text-t3 focus:border-accent"
          />
        </div>

        {/* Optional SLO Guarantees */}
        <div className="rounded-lg border border-line bg-bg p-3">
          <p className="mb-2 font-mono text-[10px] font-medium uppercase tracking-wider text-t3">
            Operational SLO Guarantees (Optional)
          </p>
          <div className="grid gap-2.5 sm:grid-cols-5">
            <input
              type="number"
              value={draft.latency}
              onChange={(e) => update({ latency: e.target.value })}
              placeholder="p99 ms (120)"
              className="rounded border border-line bg-bg-raised px-2.5 py-1.5 font-mono text-[11px] text-t1 placeholder:text-t3"
            />
            <input
              type="number"
              step="0.01"
              value={draft.availability}
              onChange={(e) => update({ availability: e.target.value })}
              placeholder="SLA % (99.95)"
              className="rounded border border-line bg-bg-raised px-2.5 py-1.5 font-mono text-[11px] text-t1 placeholder:text-t3"
            />
            <input
              type="number"
              value={draft.rateLimit}
              onChange={(e) => update({ rateLimit: e.target.value })}
              placeholder="Rate RPS (500)"
              className="rounded border border-line bg-bg-raised px-2.5 py-1.5 font-mono text-[11px] text-t1 placeholder:text-t3"
            />
            <input
              type="text"
              value={draft.auth}
              onChange={(e) => update({ auth: e.target.value })}
              placeholder="Auth (mtls/jwt)"
              className="rounded border border-line bg-bg-raised px-2.5 py-1.5 font-mono text-[11px] text-t1 placeholder:text-t3"
            />
            <label className="flex items-center gap-2 rounded border border-line bg-bg-raised px-2.5 py-1.5 font-mono text-[11px] text-t2">
              <input
                type="checkbox"
                checked={draft.idempotent}
                onChange={(e) => update({ idempotent: e.target.checked })}
                className="accent-[#5eead4]"
              />
              Idempotent
            </label>
          </div>
        </div>

        {/* Dry-Run Check Verdict Preview */}
        {publishMut.variables?.interfaces[0] === submission && publishMut.error && (
          <p className="break-words text-xs text-red" role="alert">{extractErrorMessage(publishMut.error)}</p>
        )}
        {currentCheck && checkMut.error && (
          <p className="break-words text-xs text-red" role="alert">{extractErrorMessage(checkMut.error)}</p>
        )}
        {checkResult && (
          <div
            className={cn(
              "space-y-3 rounded-xl border p-3.5",
              breaking
                ? "border-red/35 bg-red-dim/40"
                : initial ? "border-amber/35 bg-amber-dim/40" : "border-green/30 bg-green/5",
            )}
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <span
                  className={cn(
                    "rounded px-2 py-0.5 font-mono text-[10px] font-semibold uppercase",
                    breaking
                      ? "bg-red-dim text-red"
                      : initial ? "bg-amber/15 text-amber" : "bg-green/15 text-green",
                  )}
                >
                  {draft.mode === "none" ? "Checks disabled" : checkResult.requires_proposal ? "Requires review" : breaking ? "Breaking change" : initial ? "First publication" : "No blockers"}
                </span>
                <span className="text-xs font-medium text-t1">{checkResult.summary}</span>
              </div>
              <span className="font-mono text-[10.5px] uppercase text-t3">
                semver: {checkResult.change_type}
              </span>
            </div>

            {checkResult.changes?.[0]?.diff?.changes && (
              <DiffChangeList changes={checkResult.changes[0].diff.changes} />
            )}

            {(checkResult.affected_services?.length ?? 0) > 0 && (
              <div className="rounded-lg border border-line bg-bg p-3">
                <p className="mb-1.5 font-mono text-[10px] uppercase tracking-wider text-t3">
                  Impacted Downstream Consumers ({checkResult.affected_services.length})
                </p>
                <div className="space-y-1.5">
                  {checkResult.affected_services.map((a) => (
                    <div
                      key={a.service_id}
                      className="flex flex-wrap items-center justify-between gap-2 font-mono text-[11px]"
                    >
                      <span className="text-t1">
                        {a.service_name}{" "}
                        {a.owner_team_name && <span className="text-t3">({a.owner_team_name})</span>}
                      </span>
                      <span className="text-t2">
                        {formatCompact(a.observed_calls)} calls &middot;{" "}
                        {a.blocking ? (
                          <span className="text-red">blocking ack</span>
                        ) : (
                          <span className="text-t3">informational</span>
                        )}
                      </span>
                      {a.reason && <p className="w-full text-t2">{a.reason}</p>}
                    </div>
                  ))}
                </div>
              </div>
            )}
          </div>
        )}

        {/* Footer Actions */}
        <div className="flex flex-wrap items-center justify-end gap-2 border-t border-line pt-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-line px-3.5 py-1.5 text-xs text-t2 hover:bg-bg-hover"
          >
            Cancel
          </button>
          <button
            type="button"
            disabled={!valid || busy}
            onClick={() => checkMut.mutate(payload)}
            className="rounded-md border border-accent/40 bg-accent-dim px-3.5 py-1.5 text-xs font-semibold text-accent transition-colors hover:bg-accent-mid disabled:opacity-50"
          >
            {checkMut.isPending ? "Checking..." : "Dry-Run Check"}
          </button>
          <button
            type="button"
            disabled={!valid || busy}
            onClick={() => publishMut.mutate(payload)}
            className="rounded-md bg-accent px-4 py-1.5 text-xs font-semibold text-bg transition-opacity hover:opacity-90 disabled:opacity-50"
          >
            {publishMut.isPending
              ? "Publishing..."
              : checkResult?.requires_proposal
                ? "Open Breaking ChangeSet"
                : initial ? "Publish First Contract" : "Publish Contract"}
          </button>
        </div>
      </div>
    </Modal>
  );
}
