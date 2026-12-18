import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import { api, ApiError, type ReleaseTrigger, type ServiceDependency } from "@/lib/api";
import { invalidateDependencies } from "@/lib/queryInvalidation";
import { extractErrorMessage } from "@/lib/utils";

const options = [
  ["off", "Standard checks", "Keep normal compatibility and coverage checks. Remove any extra review condition."],
  ["operation_change", "Changes to this operation", "Require approval even for compatible edits. Include findings that Tessera cannot narrow to one operation."],
  ["interface_change", "Any change to this interface", "Require approval for every published edit, including changes to other operations on this interface."],
] as const;

export function ReleaseConditionModal({ dep, label, onClose }: {
  dep: ServiceDependency; label: string; onClose: () => void;
}) {
  const current = dep.release_condition?.trigger ?? "off";
  const [trigger, setTrigger] = useState<ReleaseTrigger | "off">(current);
  const qc = useQueryClient();
  const toast = useToast();
  const save = useMutation({
    mutationFn: api.setReleaseCondition,
    onSuccess: () => {
      invalidateDependencies(qc);
      toast.success(trigger === "off" ? "Release condition removed" : "Release condition saved");
    },
    onError: () => { invalidateDependencies(qc); },
  });
  const stale = save.error instanceof ApiError && (save.error.status === 409 || save.error.status === 404);
  const unavailable = save.error instanceof ApiError && save.error.status === 404 && !save.error.code;
  const ready = !stale && !save.isPending && trigger !== current && !!dep.updated_at;
  return (
    <Modal open title="Release condition" subtitle={label} onClose={onClose} pendingWrite={save.isPending}>
      <form className="space-y-4 text-xs leading-relaxed text-t2" onSubmit={(e) => {
        e.preventDefault();
        if (ready && dep.updated_at) {
          save.mutate({ id: dep.id, expected_updated_at: dep.updated_at, trigger }, { onSuccess: onClose });
        }
      }}>
        <fieldset disabled={save.isPending || stale} className="space-y-2">
          <legend className="mb-2 text-sm font-medium text-t1">When should this consumer review a release?</legend>
          {options.map(([value, title, detail]) => (
            <label key={value} className="flex cursor-pointer items-start gap-3 rounded-lg border border-line p-3 has-checked:border-accent">
              <input className="mt-1 accent-accent" type="radio" name="condition" value={value}
                checked={trigger === value} onChange={() => setTrigger(value)} />
              <span>
                <span className="block font-semibold text-t1">{title}{value === current && " · Current"}</span>
                {detail}
              </span>
            </label>
          ))}
        </fieldset>
        <p>Changing this condition can require a new review for pending releases. Only the consumer team can set it on an authenticated server.</p>
        {save.error && <p role="alert" className="text-red">
          {unavailable ? "Release condition endpoint unavailable. Check that the server supports release conditions."
            : stale ? "This declaration changed. Close this dialog and review the latest version." : extractErrorMessage(save.error)}
        </p>}
        <div className="flex flex-wrap justify-end gap-2">
          <button type="button" className="rounded-md border border-line px-3 py-2" disabled={save.isPending} onClick={onClose}>Cancel</button>
          <button type="submit" className="rounded-md bg-accent px-3 py-2 font-semibold text-bg disabled:opacity-50" disabled={!ready}>
            {save.isPending ? "Saving…" : trigger === "off" ? "Remove condition" : "Save condition"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
