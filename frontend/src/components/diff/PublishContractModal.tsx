import { useEffect, useMemo, useRef, useState, type ChangeEvent } from "react";
import { useNavigate } from "react-router-dom";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, type CompatibilityMode, type Protocol, type ServiceInterface } from "@/lib/api";
import { invalidateContracts } from "@/lib/queryInvalidation";
import {
  checkedPublishInput, checkRequest, conflictFields, contractDraft, contractFileTypes, currentRequest,
  editedInterfaces, latestDraft, mergeDraft, publishDecision, uploadProtocol, type ContractDraft, type DraftChoices,
} from "@/lib/contractDraft";
import { PROTOCOL_SAMPLES } from "@/lib/samples";
import { cn, extractErrorMessage, formatCompact } from "@/lib/utils";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import { CheckedChanges } from "./CheckedChanges";
import { ContractSource } from "./ContractSource";

function displayValue(value: string | boolean | undefined) {
  return value === undefined || value === "" ? "Not set" : String(value);
}

export function PublishContractModal({
  onClose,
  serviceId,
  serviceName,
  existingInterfaces,
  initialInterfaceId,
}: {
  onClose: () => void;
  serviceId: string;
  serviceName: string;
  existingInterfaces: ServiceInterface[];
  initialInterfaceId?: string;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();

  const [selectedId, setSelectedId] = useState(initialInterfaceId ?? existingInterfaces[0]?.id ?? "");
  const [drafts, setDrafts] = useState<Record<string, ContractDraft>>({});
  const [title, setTitle] = useState("");
  const [sourceRef, setSourceRef] = useState("");
  const [reading, setReading] = useState(false);
  const verdict = useRef<HTMLDivElement>(null);
  const waiting = useRef<HTMLParagraphElement>(null);
  const publishing = useRef(false);
  const selected = existingInterfaces.find((iface) => iface.id === selectedId);
  const baseline = useMemo(() => contractDraft(selected), [selected]);
  const draft = drafts[selectedId] ?? baseline;
  const update = (changes: Partial<ContractDraft>) => {
    setDrafts((prev) => ({
      ...prev,
      [selectedId]: { ...(prev[selectedId] ?? draft), ...changes },
    }));
  };

  const metadata = useMemo(() => ({ title, sourceRef }), [title, sourceRef]);
  const request = useMemo(() => checkRequest(draft, metadata), [draft, metadata]);
  const submission = request.input.interfaces[0];
  const duplicateName = !selectedId && existingInterfaces.some((iface) => iface.name === submission.interface_name);

  const [choices, setChoices] = useState<DraftChoices>({});
  const latestMut = useMutation({
    networkMode: "always",
    mutationFn: async (original: ContractDraft) => {
      const detail = await api.getService(serviceId);
      return latestDraft(original, detail.interfaces);
    },
  });
  const checkMut = useMutation({
    networkMode: "always",
    mutationFn: ({ input }: ReturnType<typeof checkRequest>) => api.checkService(serviceId, input),
  });
  const publishMut = useMutation({
    // A loopback server may be available offline. Never queue a publication
    // for automatic submission when the browser reconnects.
    networkMode: "always",
    mutationFn: (input: NonNullable<ReturnType<typeof checkedPublishInput>>) => api.publishService(serviceId, input),
    onSettled: () => { publishing.current = false; },
    onSuccess: (res) => {
      invalidateContracts(qc);
      if (res.changeset) {
        toast.info(res.action === "proposal_existing" ? "Already awaiting review" : "Breaking ChangeSet opened", res.summary);
      } else {
        toast.success(res.action === "no_change" ? "No changes to publish" : "Contract published", res.summary);
      }
    },
  });

  const currentCheck = currentRequest(request, checkMut.variables);
  const checkError = checkMut.error ?? publishMut.error;
  const stale = checkError instanceof ApiError && checkError.code === "CHECK_STALE" &&
    checkMut.variables?.draft.original === draft.original;
  const latest = latestMut.variables === draft ? latestMut.data : undefined;
  const loadError = latestMut.variables === draft ? latestMut.error : null;
  const plan = latest && mergeDraft(draft, latest, choices);
  const error = loadError ?? (currentCheck || stale ? checkError : null);
  const checkResult = currentCheck && !stale ? checkMut.data : undefined;
  const checkedInput = checkedPublishInput(request, checkMut.variables, checkResult);
  const decision = checkResult && publishDecision(checkResult, draft.mode);
  const change = checkResult?.changes[0];
  const baselineMoved = latestMut.data?.original === draft.original && latestMut.variables?.baseId !== draft.baseId;
  const busy = reading || latestMut.isPending || publishMut.isPending || (currentCheck && checkMut.isPending);
  const valid = Boolean(submission.interface_name && draft.spec.trim() && !duplicateName);
  const cancel = () => {
    // Once the write starts it may commit even if the dialog is dismissed.
    // Keep the draft and the server's eventual response together.
    if (publishing.current) {
      waiting.current?.focus();
      return;
    }
    const dirty = title.trim() || sourceRef.trim() || editedInterfaces(drafts).length;
    if (!dirty || window.confirm("Discard unsaved edits in this dialog?")) {
      onClose();
    }
  };
  const check = () => {
    if (busy || publishing.current || !valid) return;
    const run = (next: ContractDraft) => {
      if (next !== draft) setDrafts((prev) => ({ ...prev, [selectedId]: next }));
      publishMut.reset();
      checkMut.mutate(checkRequest(next, metadata));
    };
    if (!stale) return run(draft);
    if (plan) {
      if (plan.resolved) run(plan.resolved);
      return;
    }
    setChoices({});
    latestMut.mutate(draft, {
      onSuccess: (snapshot) => {
        const { resolved } = mergeDraft(draft, snapshot);
        if (resolved) run(resolved);
      },
    });
  };
  const publish = () => {
    if (busy || publishing.current || !valid || !decision?.action || !checkedInput) return;
    if (editedInterfaces(drafts).some((id) => id !== selectedId) &&
        !window.confirm(`Continue with ${submission.interface_name} and discard unsaved edits to other interfaces?`)) return;
    publishing.current = true;
    publishMut.mutate(checkedInput, {
      onSuccess: (res) => {
        onClose();
        if (res.changeset) navigate(`/changesets/${res.changeset.id}`);
      },
    });
  };

  // Editing an overlap hides the old choices. Keep focus in the editor
  // until a new response arrives, even though the stale warning remains.
  const feedback = latest ?? loadError ?? checkResult ?? (currentCheck ? checkError : null);
  useEffect(() => {
    if (publishMut.isPending) {
      waiting.current?.focus();
    } else if (feedback) {
      verdict.current?.focus({ preventScroll: true });
      verdict.current?.scrollIntoView({ block: "start" });
    }
  }, [feedback, publishMut.isPending]);

  const handleFileUpload = async (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) return;
    e.target.value = "";
    setReading(true);
    try {
      const spec = await file.text();
      const protocol = uploadProtocol(file.name, spec);
      if (selected && protocol !== selected.protocol) {
        toast.error(`Select a matching interface for this file (${protocol}).`);
        return;
      }
      if (!canReplaceSpec(spec)) return;
      update({ protocol, spec });
    } catch (err) {
      toast.error("Could not read contract", extractErrorMessage(err));
    } finally {
      setReading(false);
    }
  };

  const canReplaceSpec = (spec: string) => draft.spec === draft.original.spec || draft.spec === spec ||
    window.confirm("Replace your unsaved edits to the specification?");
  const loadSample = (protocol: "openapi" | "grpc" | "graphql") => {
    const spec = PROTOCOL_SAMPLES[protocol].newSpec;
    if (canReplaceSpec(spec)) update({ protocol, spec, name: draft.name || `${protocol}-api` });
  };

  return (
    <Modal
      open
      onClose={cancel}
      title={`${initialInterfaceId ? "Check changes" : "Publish Contract"} — ${serviceName}`}
      subtitle="Check this draft first. Review the diff and affected services before you publish or open a ChangeSet."
      size="xl"
    >
      <fieldset disabled={reading || latestMut.isPending || publishMut.isPending} className="min-w-0 space-y-4">
        {existingInterfaces.length > 0 && (
          <label className="block text-xs text-t2">
            Contract to update
            <select
              value={selectedId}
              onChange={(e) => {
                latestMut.reset();
                checkMut.reset();
                publishMut.reset();
                setSelectedId(e.target.value);
              }}
              className="mt-1 w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            >
              {existingInterfaces.map((iface) => (
                <option key={iface.id} value={iface.id}>
                  {iface.name} · {iface.protocol} · {drafts[iface.id]?.baseVersion ?? iface.active_contract?.version ?? "unpublished"}
                </option>
              ))}
              <option value="">Create a new interface</option>
            </select>
          </label>
        )}
        <div className="grid gap-3 sm:grid-cols-3">
          <div>
            <label htmlFor="interface-name" className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Interface name
            </label>
            <input
              id="interface-name"
              value={draft.name}
              disabled={Boolean(selected)}
              onChange={(e) => update({ name: e.target.value })}
              placeholder="http-api"
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            />
            {duplicateName && <p className="mt-1 text-xs text-amber">Select this interface above to update it.</p>}
          </div>

          <div>
            <label htmlFor="contract-protocol" className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Protocol
            </label>
            <select
              id="contract-protocol"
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
            <label htmlFor="contract-compatibility" className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Compatibility Mode
            </label>
            <select
              id="contract-compatibility"
              aria-describedby="contract-mode-help"
              value={draft.mode}
              onChange={(e) => update({ mode: e.target.value as CompatibilityMode })}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            >
              <option value="backward">backward</option>
              <option value="forward">forward</option>
              <option value="full">full</option>
              <option value="none">none</option>
            </select>
            <p id="contract-mode-help" className={cn("mt-1 text-xs", draft.mode === "none" ? "text-amber" : "text-t3")}>
              {draft.mode === "none" ? "Disables checks for this and future versions until you change the mode." : "Becomes the default for future versions when published."}
            </p>
          </div>
        </div>

        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label htmlFor="contract-title" className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Change Title
            </label>
            <input
              id="contract-title"
              type="text"
              value={title}
              onChange={(e) => setTitle(e.target.value)}
              placeholder="Add idempotency_key header to POST /orders"
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 text-xs text-t1"
            />
          </div>
          <div>
            <label htmlFor="contract-source-ref" className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Source Ref (PR / Commit)
            </label>
            <input
              id="contract-source-ref"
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
              <label className="cursor-pointer rounded border border-line-strong bg-bg-surface focus-within:outline focus-within:outline-accent px-2 py-0.5 font-mono text-[10px] text-t1 hover:border-accent/50">
                {draft.protocol === "grpc" && draft.spec ? "Replace entire spec" : "Upload File"}
                <input
                  type="file"
                  accept={contractFileTypes}
                  onChange={handleFileUpload}
                  className="sr-only"
                />
              </label>
            </div>
          </div>
          <ContractSource key={selectedId} protocol={draft.protocol} spec={draft.spec} onEdit={(spec) => update({ spec })} />
        </div>

        {/* Optional SLO Guarantees */}
        <div className="rounded-lg border border-line bg-bg p-3">
          <p className="mb-2 font-mono text-[10px] font-medium uppercase tracking-wider text-t3">
            Operational SLO Guarantees (Optional)
          </p>
          <div className="grid grid-cols-2 items-end gap-2.5 sm:grid-cols-5">
            {([
              ["latency", "P99 latency (ms)", "120"],
              ["availability", "Availability (%)", "99.95"],
              ["rateLimit", "Rate limit (RPS)", "500"],
              ["auth", "Auth scheme", "mtls/jwt"],
            ] as const).map(([key, label, placeholder]) => (
              <label key={key} className="block min-w-0 text-[11px] text-t2">
                {label}
                <input
                  type={key === "auth" ? "text" : "number"}
                  step={key === "availability" ? "0.01" : undefined}
                  value={draft[key]}
                  onChange={(e) => update({ [key]: e.target.value })}
                  placeholder={placeholder}
                  className="mt-1 block w-full rounded border border-line bg-bg-raised px-2.5 py-1.5 font-mono text-[11px] text-t1 placeholder:text-t3"
                />
              </label>
            ))}
            <label className="flex items-center gap-2 rounded border border-line bg-bg-raised px-2.5 py-1.5 font-mono text-[11px] text-t2">
              <input
                type="checkbox"
                checked={!!draft.idempotent}
                onChange={(e) => update({ idempotent: e.target.checked || (draft.original.idempotent == null ? undefined : false) })}
                className="accent-[#5eead4]"
              />
              Idempotent
            </label>
          </div>
        </div>

      </fieldset>

      <div ref={verdict} tabIndex={-1} role="region" aria-label="Contract check"
        className="mt-4 scroll-mt-3 space-y-3 text-xs [overflow-wrap:anywhere]">
        {latest && plan ? (
          <div className="space-y-3 rounded-lg border border-amber/30 bg-amber-dim p-3 text-t2">
            <h3 className="font-semibold text-amber">Resolve overlapping edits before checking</h3>
            <p>Your draft and {latest.baseVersion ? `v${latest.baseVersion}` : "the active contract"} changed the same fields.
              Choose a value for each. Untouched fields will use the latest values.</p>
            {plan.conflicts.map((key) => (
              <fieldset key={key} className="min-w-0 space-y-2 rounded-md border border-line bg-bg p-3">
                <legend className="px-1 font-semibold text-t1">{conflictFields[key]}</legend>
                {key === "spec" ? (
                  <>
                    <p>Keeping your draft replaces the entire latest specification. To combine edits, update the draft above and recheck.</p>
                    {(["original", "latest", "draft"] as const).map((version) => (
                      <details key={version}>
                        <summary className="cursor-pointer py-1 text-accent">
                          {version === "original" ? "Original specification" : version === "latest" ? "Latest specification" : "Draft specification"}
                        </summary>
                        <ContractSource protocol={draft.protocol}
                          spec={version === "original" ? draft.original.spec : version === "latest" ? latest.spec : draft.spec} />
                      </details>
                    ))}
                  </>
                ) : <p>Original · {displayValue(draft.original[key])}</p>}
                {(["latest", "draft"] as const).map((choice) => (
                  <label key={choice} className="flex cursor-pointer items-start gap-2 py-1 text-t1">
                    <input type="radio" name={`resolve-${key}`} className="accent-accent"
                      checked={choices[key] === choice}
                      onChange={() => setChoices((prev) => ({ ...prev, [key]: choice }))} />
                    <span>{choice === "latest" ? "Use latest" : "Use my draft"}
                      {key !== "spec" && ` · ${displayValue(choice === "latest" ? latest[key] : draft[key])}`}</span>
                  </label>
                ))}
              </fieldset>
            ))}
          </div>
        ) : stale ? (
          <div role="alert" className="space-y-1 rounded-lg border border-amber/30 bg-amber-dim p-3 text-t2">
            <p className="font-semibold text-amber">Check out of date. Nothing was published.</p>
            <p>{extractErrorMessage(error)}</p>
            <p>Your draft is intact. Recheck to keep the latest values for untouched fields and resolve any overlapping edits.</p>
          </div>
        ) : error && (
          <p className="text-red" role="alert">{extractErrorMessage(error)}</p>
        )}
        {checkResult && !checkedInput && (
          <p role="alert" className="text-amber">This server did not return a check token. Update Tessera and check again before publishing.</p>
        )}
        {checkResult && decision && (
          <div
            className={cn(
              "space-y-3 rounded-xl border p-3.5",
              decision.tone === "danger" && "border-red/35 bg-red-dim/40",
              decision.tone === "warning" && "border-amber/35 bg-amber-dim/40",
              decision.tone === "success" && "border-green/30 bg-green/5",
              decision.tone === "neutral" && "border-line bg-bg",
            )}
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div role="status" className="min-w-0 space-y-1.5">
                <span
                  className={cn(
                    "rounded px-2 py-0.5 font-mono text-[10px] font-semibold uppercase",
                    decision.tone === "danger" && "bg-red-dim text-red",
                    decision.tone === "warning" && "bg-amber/15 text-amber",
                    decision.tone === "success" && "bg-green/15 text-green",
                    decision.tone === "neutral" && "bg-bg-raised text-t2",
                  )}
                >
                  {decision.badge}
                </span>
                <p className="font-medium text-t1">{decision.summary}</p>
              </div>
              {decision.action && change && (
                <span className="font-mono text-[10.5px] uppercase text-t3">
                  {change.current_version && `v${change.current_version} → `}v{change.proposed_version} · {checkResult.change_type}
                </span>
              )}
            </div>

            {baselineMoved && (
              <p className="text-t2">
                Rechecked on v{draft.baseVersion}. Unedited fields and guarantees use the latest values.
              </p>
            )}

            {(checkResult.affected_services?.length ?? 0) > 0 && (
              <div className="rounded-lg border border-line bg-bg p-3">
                <p className="mb-1.5 font-mono text-[10px] uppercase tracking-wider text-t3">
                  Impacted Downstream Consumers ({checkResult.affected_services.length})
                </p>
                <div className="max-h-44 space-y-1.5 overflow-y-auto"
                  tabIndex={checkResult.affected_services.length > 2 ? 0 : undefined}>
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
                        {formatCompact(a.observed_calls)} observed calls &middot;{" "}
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
            {checkResult.requires_proposal && !checkResult.affected_services?.length && (
              <p className="text-amber">No affected callers identified. Check caller coverage before approving a release.</p>
            )}
            {change && decision.action && <CheckedChanges key={checkMut.submittedAt} changes={change.diff.changes ?? []} />}
          </div>
        )}

        {/* Footer Actions */}
        {!currentCheck && !stale && checkMut.variables && <p role="status" className="text-t2">Draft changed. Run a new check before publishing.</p>}
        {publishMut.isPending && (
          <p ref={waiting} role="status" tabIndex={0} className="text-t1">
            Waiting for the server. This dialog will stay open until the request finishes.
          </p>
        )}
        <div className="flex flex-wrap items-center justify-end gap-2 border-t border-line pt-3">
          <button
            type="button"
            onClick={cancel}
            disabled={publishMut.isPending}
            className="rounded-md border border-line px-3.5 py-1.5 text-xs text-t2 hover:bg-bg-hover disabled:opacity-50"
          >
            Cancel
          </button>
          <button
            type="button"
            disabled={!valid || busy || (!!plan && !plan.resolved)}
            onClick={check}
            className={cn("rounded-md border border-accent/40 px-3.5 py-1.5 text-xs font-semibold disabled:opacity-50",
              checkedInput ? "bg-accent-dim text-accent hover:bg-accent-mid" : "bg-accent text-bg hover:opacity-90")}
          >
            {reading ? "Reading file…" : latestMut.isPending ? "Loading latest…" : currentCheck && checkMut.isPending ? "Checking…"
              : plan ? "Apply choices and recheck" : stale ? "Recheck latest" : "Dry-Run Check"}
          </button>
          {checkResult && checkedInput && decision?.action && (
            <button
              type="button"
              disabled={!valid || busy}
              onClick={publish}
              className="rounded-md bg-accent px-4 py-1.5 text-xs font-semibold text-bg transition-opacity hover:opacity-90 disabled:opacity-50"
            >
              {publishMut.isPending ? (checkResult.requires_proposal ? "Opening review…" : "Publishing…") : decision.action}
            </button>
          )}
        </div>
      </div>
    </Modal>
  );
}
