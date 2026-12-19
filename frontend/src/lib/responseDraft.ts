import type { AckResponse, Acknowledgment } from "./api";

function formatLocalDateTime(value: string): string {
  const d = new Date(value);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export interface ResponseDraft {
  revision: string;
  notes: string;
  deadline: string;
  // When explicitly editing a copy, clearing a field is intentional.
  copied?: boolean;
  // After a successful write or a 409, the old revision is no longer
  // trustworthy, even if the following GET failed or returned cached data.
  superseded?: string;
}

export function responseDraft(saved?: Acknowledgment, copy = false): ResponseDraft {
  return {
    revision: saved?.id || "none",
    ...(copy && { copied: true }),
    notes: copy ? saved?.notes ?? "" : "",
    deadline: copy && saved?.migration_deadline
      ? formatLocalDateTime(saved.migration_deadline)
      : "",
  };
}

export function responseState(draft: ResponseDraft, saved?: Acknowledgment) {
  const revision = saved?.id || "none";
  if (revision === draft.superseded) return "waiting";
  return revision === draft.revision ? "current" : "changed";
}

// A repeated approval can release a hold after a coverage gap is resolved.
// The other actions must not erase a saved response on a second click.
export function unchangedResponse(draft: ResponseDraft, response: AckResponse, saved?: Acknowledgment) {
  return saved?.response === response && response !== "approved" && !draft.copied &&
    !draft.notes.trim() && (response !== "migrating" || !draft.deadline);
}

export function responseInput(consumerId: string, draft: ResponseDraft, response: AckResponse, saved?: Acknowledgment) {
  const existing = saved?.response === response && saved.id === draft.revision ? saved : undefined;
  const keep = draft.copied ? undefined : existing;
  const previous = existing?.migration_deadline;
  const deadline = draft.deadline
    ? previous && responseDraft(existing, true).deadline === draft.deadline ? previous : new Date(draft.deadline).toISOString()
    : keep?.migration_deadline;
  return {
    consumer_service_id: consumerId,
    expected_acknowledgment_id: draft.revision,
    response,
    notes: draft.notes.trim() || keep?.notes || undefined,
    migration_deadline: response === "migrating" ? deadline : undefined,
  };
}

// Each edit creates a new draft. A response to an older submission must
// never clear notes or dates entered while the request was in flight.
export function afterResponse(current: ResponseDraft, submitted: ResponseDraft, response: AckResponse, savedId?: string): ResponseDraft {
  const clear = !!savedId && current === submitted;
  return {
    revision: savedId || submitted.revision,
    superseded: submitted.revision,
    notes: clear ? "" : current.notes,
    deadline: clear && response === "migrating" ? "" : current.deadline,
  };
}
