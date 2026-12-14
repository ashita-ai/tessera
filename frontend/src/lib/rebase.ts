import type {
  AffectedService, ChangeSet, RebaseChoices, RebaseConflict, RebaseInput, RebasePreview, RebaseValue,
} from "./api";

export interface RebaseDraft {
  id: string;
  baseline: string;
  choices: RebaseChoices;
}

function pinnedChoices(choices: RebaseChoices, conflict: RebaseConflict) {
  const name = conflict.interface_name;
  if (!Object.hasOwn(choices, name) || choices[name].active_contract_id !== conflict.active_contract_id) return;
  return choices[name].paths;
}

export function selectedValue(choices: RebaseChoices, conflict: RebaseConflict, path: string) {
  const paths = pinnedChoices(choices, conflict);
  return paths && Object.hasOwn(paths, path) ? paths[path] : undefined;
}

export function chooseValue(draft: RebaseDraft, conflict: RebaseConflict, path: string, value: RebaseValue): RebaseDraft {
  if (!conflict.active_contract_id || !conflict.overlaps?.some((o) => o.path === path)) return draft;
  return {
    ...draft,
    choices: {
      ...draft.choices,
      [conflict.interface_name]: {
        active_contract_id: conflict.active_contract_id,
        // JSON pointers are opaque. Decoding their slash or tilde escapes
        // could target a different key when the server repeats the merge.
        paths: { ...pinnedChoices(draft.choices, conflict), [path]: value },
      },
    },
  };
}

export function resolutionProgress(conflicts: RebaseConflict[], choices: RebaseChoices) {
  let total = 0;
  let resolved = 0;
  let manual = false;
  for (const conflict of conflicts) {
    if (!conflict.active_contract_id || !conflict.overlaps?.length) manual = true;
    for (const overlap of conflict.overlaps ?? []) {
      total++;
      if (selectedValue(choices, conflict, overlap.path)) resolved++;
    }
  }
  return { total, resolved, manual, complete: !manual && total > 0 && resolved === total };
}

export function checkedRebaseInput(
  change: ChangeSet,
  baseline: string,
  draft: RebaseDraft | undefined,
  checked: RebaseDraft | undefined,
  preview: RebasePreview | undefined,
): RebaseInput | undefined {
  // A late preview can never authorize a different choice or another page.
  if (!draft || checked !== draft || draft.baseline !== baseline || draft.id !== change.id || change.status !== "pending") return;
  if (preview?.status !== "ready" || preview.conflicts?.length || !preview.rebase_token?.trim()) return;
  const check = preview.check;
  if (!check?.requires_proposal || check.service_id !== change.service_id || !check.changes?.length) return;
  if (check.changes.some((item) => !item.raw_spec?.trim() || !item.proposed_version || !item.diff)) return;
  return { choices: draft.choices, rebase_token: preview.rebase_token };
}

export function rebaseConsumers(original: AffectedService[], merged: AffectedService[]) {
  const before = new Set(original.map((svc) => svc.service_id));
  const after = new Set(merged.map((svc) => svc.service_id));
  return {
    added: merged.filter((svc) => !before.has(svc.service_id)),
    retained: merged.filter((svc) => before.has(svc.service_id)),
    removed: original.filter((svc) => !after.has(svc.service_id)),
  };
}
