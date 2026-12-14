import { useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, loadServiceCatalog, type Service } from "@/lib/api";
import { declaredDependency, dependencyDraft, dependencyOperations } from "@/lib/dependencyDraft";
import { invalidateDependencies } from "@/lib/queryInvalidation";
import { extractErrorMessage } from "@/lib/utils";
import { Modal } from "./Modal";
import { useToast } from "./Toast";

const control = "block w-full min-w-0 rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1";
const label = "mb-1 block text-[11px] font-medium uppercase tracking-wider text-t2";

export function RegisterDependencyModal({ consumer, initial, onClose }: {
  consumer: Service;
  initial: { producerId?: string; operationKey?: string };
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const editing = !!initial.producerId;
  const [producerId, setProducerId] = useState(initial.producerId ?? "");
  const [operation, setOperation] = useState(initial.operationKey ?? "*");
  const [drafts, setDrafts] = useState<Record<string, { raw: string; baseline: string }>>({});
  const catalog = useQuery({
    queryKey: ["services"],
    queryFn: loadServiceCatalog,
    enabled: !editing,
  });
  const producers = catalog.data?.services.filter((s) => s.id !== consumer.id) ?? [];
  const producer = useQuery({
    queryKey: ["service", producerId],
    queryFn: () => api.getService(producerId),
    enabled: !!producerId,
    staleTime: 0,
  });
  const detail = producer.data;
  const key = operation.trim();
  const existing = declaredDependency(detail?.downstream ?? [], consumer.id, producerId, key);
  const iface = detail?.interfaces?.find((item) => item.id === existing?.interface_id);
  const operations = useMemo(() => dependencyOperations(detail?.interfaces ?? []), [detail]);
  const keys = useMemo(() => Array.from(operations.keys()).sort(), [operations]);
  const selected = operations.get(key);
  const unknown = !!key && key !== "*" && !!keys.length && !selected;
  const current = existing?.used_fields?.join(", ") ?? "";
  const scope = JSON.stringify([producerId, key]);
  const baseline = JSON.stringify([existing?.id, existing?.interface_id, existing?.used_fields ?? []]);
  const draft = drafts[scope];
  const changed = draft && draft.baseline !== baseline;
  const raw = draft?.raw ?? current;
  const body = dependencyDraft(consumer.id, producerId, operation, operations, raw);
  const unchanged = existing && body?.used_fields.join(", ") === current;
  const incomplete = detail?.interfaces?.some((iface) => iface.active_contract_id && !iface.active_contract);
  const missing = editing && !existing;
  const inferred = detail?.downstream?.some((dep) => dep.consumer_service_id === consumer.id &&
    dep.source === "static" && dep.operation_key === "*" && !dep.interface_id);
  const save = useMutation({
    mutationFn: api.upsertDependency,
    onSuccess: () => {
      invalidateDependencies(qc);
      toast.success(existing ? "Dependency updated" : "Dependency registered");
    },
    onError: (err) => {
      toast.error("Could not save dependency", extractErrorMessage(err));
      producer.refetch();
    },
  });
  const loadError = producer.error ?? (editing ? null : catalog.error);
  const ready = detail?.service.id === producerId && !producer.isFetching && !loadError &&
    !incomplete && !missing && !save.isPending && !unchanged && !changed;
  return (
    <Modal open onClose={onClose} title={editing ? "Edit Dependency" : "Register Dependency"}
      subtitle={`Declare what ${consumer.name} uses from an upstream service.`}>
      <form onSubmit={(e) => {
        e.preventDefault();
        if (ready && body) save.mutate({ ...body, expected_updated_at: existing?.updated_at ?? "" }, { onSuccess: onClose });
      }} className="space-y-4 text-xs leading-relaxed text-t2">
        {!editing && (
          <div>
            <label className={label} htmlFor="dep-producer">Producer service</label>
            <select className={control} id="dep-producer" required value={producerId}
              disabled={save.isPending || !producers.length}
              onChange={(e) => { setProducerId(e.target.value); setOperation("*"); }}>
              <option value="" disabled>Choose a producer</option>
              {producers.map((s) => <option key={s.id} value={s.id}>{s.name} · {s.environment}</option>)}
            </select>
            {catalog.isLoading && <p role="status">Loading services…</p>}
            {catalog.isSuccess && !producers.length && <p>Add another service before declaring a dependency.</p>}
          </div>
        )}
        {loadError || incomplete ? (
          <p role="alert" className="text-red">
            {loadError ? extractErrorMessage(loadError) : "Could not load all active contracts."}{" "}
            <button type="button" className="underline"
              onClick={() => producer.error || incomplete ? producer.refetch() : catalog.refetch()}>Retry</button>
          </p>
        ) : producer.isLoading ? (
          <p role="status">Loading operations and declarations…</p>
        ) : detail && (
          <>
            {editing ? (
              <p className="font-mono text-t1">{detail.service.name} · {key === "*" ? "All operations (*)" : key}</p>
            ) : (
              <div>
                <label className={label} htmlFor="dep-operation">Operation key</label>
                {keys.length ? (
                  <select className={control} id="dep-operation" value={key} disabled={save.isPending}
                    onChange={(e) => setOperation(e.target.value)}>
                    <option value="*">All operations (*)</option>
                    {unknown && <option value={key} disabled>{key}</option>}
                    {keys.map((op) => <option value={op} key={op}>{op}</option>)}
                  </select>
                ) : (
                  <>
                    <input className={control} id="dep-operation" required value={operation}
                      disabled={save.isPending} aria-describedby="dep-custom" spellCheck={false}
                      onChange={(e) => setOperation(e.target.value)} />
                    <p id="dep-custom" className="mt-1">No active operations. Enter a custom key or * for all operations.</p>
                  </>
                )}
                {selected && <p className="mt-1">{selected.interfaces.join(", ")} · {key}</p>}
              </div>
            )}
            {missing || unknown ? (
              <p role="alert" className="text-red">{missing
                ? "This declaration no longer exists. Reopen Register Dependency to add it again."
                : "This key is no longer active. Register a dependency on a current operation or *."}</p>
            ) : key && (
              <>
                {inferred && key !== "*" && (
                  <p>Specific declarations can narrow the inferred link. Declare every operation this caller uses.</p>
                )}
                <div>
                  {existing && (
                    <p role="status" className="mb-3 rounded-md border border-line bg-bg-surface p-2">
                      Current declaration{iface ? ` on ${iface.name}` : ""} covers <strong>{current || "all response fields"}</strong>.
                      {" "}Saving replaces this field list for {key === "*" ? "all operations" : key}.
                    </p>
                  )}
                  {changed && (
                    <p role="alert" className="mb-2 text-red">
                      This declaration changed while you were editing.{" "}
                      <button type="button" className="underline"
                        onClick={() => setDrafts({ ...drafts, [scope]: { raw: current, baseline } })}>
                        Load current fields
                      </button>
                    </p>
                  )}
                  <label className={label} htmlFor="dep-fields">Used response fields</label>
                  <input className={control} id="dep-fields" value={raw} spellCheck={false}
                    disabled={save.isPending || !!changed} aria-describedby="dep-field-help" aria-invalid={!body}
                    placeholder="All response fields"
                    onChange={(e) => setDrafts({ ...drafts, [scope]: { raw: e.target.value, baseline } })} />
                  <p id="dep-field-help" className="mt-1">Leave blank to check all fields. A comma-separated list limits checks to those fields.</p>
                  {!body && <p role="alert" className="text-red">Remove empty entries or clear the whole list.</p>}
                  {current && !raw.trim() && <p role="status" className="text-accent">Saving restores all response fields.</p>}
                  {!!selected?.fields.size && (
                    <details className="mt-2">
                      <summary className="cursor-pointer text-accent">Contract response fields ({selected.fields.size})</summary>
                      <p className="mt-1 max-h-28 overflow-y-auto font-mono text-[11px]">{[...selected.fields].join(", ")}</p>
                    </details>
                  )}
                </div>
              </>
            )}
          </>
        )}
        <div className="flex flex-wrap justify-end gap-2 border-t border-line pt-3">
          <button type="button" onClick={onClose}
            className="rounded-md border border-line px-3 py-2 text-t2 hover:bg-bg-hover">Cancel</button>
          <button type="submit" disabled={!ready || !body}
            className="rounded-md bg-accent px-4 py-2 font-semibold text-bg disabled:opacity-50">
            {save.isPending ? "Saving…" : existing ? "Update Dependency" : "Save Dependency"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
