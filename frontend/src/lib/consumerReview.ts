import type { ConsumerReview } from "./api";

// A deep link selects a service, never a different pending reviewer. Require
// the saved decision behind the write precondition before editing a response.
export function consumerReviewProblem(data: ConsumerReview, id: string, consumerId: string) {
  if (!consumerId || id !== data.changeset_id || data.consumer_id !== consumerId) {
    return "The registry returned a different assignment. Check the review and service IDs.";
  }
  if (data.conflict_code || data.state === "conflict") {
    return "The proposal or its impact changed. The producer needs to check the full review.";
  }
  if (data.status !== "pending" || data.state === "closed") {
    return "This review has closed. Check the recorded decision or open the replacement.";
  }
  if (data.state === "outside_scope") {
    return "This service has no assignment in the current review. Other callers may still be affected.";
  }
  if (!data.impact || data.impact.service_id !== consumerId || !data.previous_response_id) {
    return "The registry could not confirm this consumer’s current impact. Check the full review.";
  }
  const saved = data.saved_response;
  if (data.previous_response_id !== (saved?.id ?? "none") || saved?.response !== data.response ||
      (saved && (saved.consumer_service_id !== consumerId || saved.changeset_id !== id))) {
    return "The last response could not be verified. Check the full review before replacing it.";
  }
  return "";
}

export function publicationHint(data: ConsumerReview) {
  if (data.coverage_gap_count) {
    return "Unresolved caller evidence still holds publication. The producer needs to check the coverage gaps.";
  }
  if (data.response === "ready") {
    return "Your team is ready. The producer must confirm publication after all required teams consent.";
  }
  if (data.producer_confirmation_required) {
    return "Another consumer requested producer confirmation. Publication currently requires a separate decision.";
  }
  if (!data.impact?.blocking) return "Your response is advisory. Publication does not require your approval.";
  if (data.approval_can_publish) return "Approving now can publish all contracts in this proposal.";
  return "Other decisions are outstanding. Approving can publish if the other teams finish first.";
}
