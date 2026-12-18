import type { ReceiptRef } from "./api";

export interface EvidenceRow {
  consumer?: string;
  consumer_id?: string;
  operation?: string;
  interface_name?: string;
  source: string;
  disposition: string;
  match?: string;
  observed_calls?: number;
  call_site?: string;
  used_fields?: string[];
  excluded_fields?: string[];
  affected_fields?: string[];
}

interface RecordedDecision {
  version: number;
  id: string;
  changeset_id: string;
  recorded_at: string;
  phase: "proposed" | "published";
  decision: "pending" | "approved" | "overridden";
  obligations: {
    consumer: string;
    consumer_id: string;
    blocking: boolean;
    satisfied: boolean;
    authenticated_by?: { key_id: string };
    response?: string;
    attestations?: {
      statement: { verification_key: string; report_sha256: string };
    }[];
  }[];
  coverage_gaps?: string[];
  evidence: {
    dependencies: number;
    retired: number;
    outside_scope: number;
    has_observed_traffic: boolean;
    unmatched_observations: number;
    unknown_callers: boolean;
    unreadable_baselines?: string[];
    rows: EvidenceRow[] | null;
  };
}

export function recordedDecision(raw: string, ref: ReceiptRef, review: string, published: boolean): RecordedDecision {
  const receipt = JSON.parse(raw);
  const doc = receipt?.document;
  if (receipt?.id !== ref.id || receipt?.sha256 !== ref.sha256 || doc?.id !== ref.id ||
      doc?.version !== 1 || doc.changeset_id !== review ||
      doc.phase !== (published ? "published" : "proposed") ||
      !(published ? ["approved", "overridden"].includes(doc.decision) : doc.decision === "pending") ||
      !Array.isArray(doc.obligations) || !doc.evidence || !(doc.evidence.rows === null || Array.isArray(doc.evidence.rows))) {
    throw new Error("This receipt does not match the selected review.");
  }
  return doc;
}

const decisions: Record<string, string> = {
  compatible: "Compatible change",
  release_condition: "Consumer requires review",
  review_required: "Affected by a break",
  verify_usage: "Operation unknown · verify usage",
  projection_excluded: "Changed fields outside declared usage",
  narrowed_by_declaration: "Scope narrowed by declaration",
  caller_unknown: "Caller unidentified",
  candidate_callers: "Known candidates · caller unconfirmed",
};

export function explainEvidence(row: EvidenceRow) {
  const detail = [
    row.match === "declared_wildcard" && "All operations declared",
    row.match === "ambiguous_route" && "Multiple possible matches",
    row.match === "unscoped_interface" && "Interface uncertain",
    row.used_fields?.length && "Uses " + row.used_fields.join(", "),
    row.affected_fields?.length && "Affected " + row.affected_fields.join(", "),
    row.excluded_fields?.length && "Excluded " + row.excluded_fields.join(", "),
    row.observed_calls && row.observed_calls.toLocaleString() + " observed calls",
    row.call_site,
  ].filter(Boolean).join(" · ");
  return { label: Object.hasOwn(decisions, row.disposition) ? decisions[row.disposition] : "Unclassified evidence", detail };
}
