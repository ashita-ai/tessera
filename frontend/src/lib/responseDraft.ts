import { format } from "date-fns";
import type { AckResponse, Acknowledgment } from "./api";

export interface ResponseDraft {
  revision: string;
  notes: string;
  deadline: string;
  // After a successful write or a 409, the old revision is no longer
  // trustworthy, even if the following GET failed or returned cached data.
  superseded?: string;
}

export function responseDraft(saved?: Acknowledgment, copy = false): ResponseDraft {
  return {
    revision: saved?.id || "none",
    notes: copy ? saved?.notes ?? "" : "",
    deadline: copy && saved?.migration_deadline
      ? format(new Date(saved.migration_deadline), "yyyy-MM-dd'T'HH:mm")
      : "",
  };
}

export function responseState(draft: ResponseDraft, saved?: Acknowledgment) {
  const revision = saved?.id || "none";
  if (revision === draft.superseded) return "waiting";
  return revision === draft.revision ? "current" : "changed";
}

export function responseInput(consumerId: string, draft: ResponseDraft, response: AckResponse) {
  return {
    consumer_service_id: consumerId,
    expected_acknowledgment_id: draft.revision,
    response,
    notes: draft.notes.trim() || undefined,
    migration_deadline: response === "migrating" && draft.deadline
      ? new Date(draft.deadline).toISOString()
      : undefined,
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
