import type { ReceiptRef, ReleaseStatus } from "./api";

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

export interface RecordedCheck {
  statement: {
    type: string;
    verification_key: string;
    report_sha256: string;
    consumer_commits?: string[];
    producer_artifacts?: string[];
  };
}

// These are claims in the recorded statements. Verification with a
// separately trusted key and report still happens in the deployment job.
export function testedCommits({ statement }: RecordedCheck): string[] {
  const commits = statement.consumer_commits;
  if (!(statement.type === "tessera.consumer-check.passed/v2" || validArtifactStatement(statement)) ||
      !Array.isArray(commits) || commits.length > 32 ||
      !commits.every((sha, i) => validCommit(sha) && (!i || sha > commits[i - 1]))) return [];
  return commits;
}

function validArtifacts(items: string[]) {
  if (!items.length || items.length > 16) return false;
  const roles = new Set<string>();
  for (const item of items) {
    if (typeof item !== "string" || !/^[a-z][a-z0-9._-]{0,62}=sha256:(?!0{64}$)[0-9a-f]{64}$/.test(item)) return false;
    roles.add(item.split("=")[0]);
  }
  return roles.size === items.length;
}

function validArtifactStatement(s: RecordedCheck["statement"]) {
  const list = s.producer_artifacts;
  return s.type === "tessera.consumer-check.passed/v3" && Array.isArray(list) &&
    validArtifacts(list) && list.every((v, i) => !i || v > list[i-1]);
}

export function testedArtifacts({ statement }: RecordedCheck): string[] {
  return validArtifactStatement(statement) ? statement.producer_artifacts ?? [] : [];
}

export function compareArtifacts(checks: RecordedCheck[], input: string) {
  if (!input.trim()) return null;
  const wanted = input.trim().split(/\s+/);
  if (!validArtifacts(wanted)) return { invalid: true } as const;
  const differences = new Set<string>();
  let matched = 0;
  for (const check of checks) {
    const signed = testedArtifacts(check);
    if (signed.length === wanted.length && signed.every(value => wanted.includes(value))) {
      matched++;
      continue;
    }
    for (const pin of [...wanted, ...signed]) {
      if (wanted.includes(pin) !== signed.includes(pin)) differences.add(pin.split("=")[0]);
    }
  }
  return { invalid: false, matched, total: checks.length, differences: [...differences].sort() } as const;
}

function validCommit(sha: string) {
  return typeof sha === "string" && /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/.test(sha) && !/^0+$/.test(sha);
}

export function compareConsumerCommits(checks: RecordedCheck[], input: string) {
  const deployed = [...new Set(input.split(/[\s,]+/).filter(Boolean))];
  if (!deployed.length) return null;
  if (!deployed.every(validCommit)) return { invalid: true } as const;
  const reports = checks.map(testedCommits);
  return {
    invalid: false,
    total: deployed.length,
    missing: deployed.filter(sha => !reports.length || reports.some(commits => !commits.includes(sha))),
  } as const;
}

export interface RecordedDecision {
  version: number;
  id: string;
  changeset_id?: string;
  service_id: string;
  environment: string;
  interfaces: { id: string; contract_id?: string; name: string; version: string; baseline_version?: string }[];
  recorded_at: string;
  phase: "proposed" | "published";
  decision: "pending" | "approved" | "automatic" | "overridden";
  finalization_token?: string;
  authenticated_by?: { key_id: string; team_id: string };
  obligations: {
    consumer: string;
    consumer_id: string;
    blocking: boolean;
    satisfied: boolean;
    authenticated_by?: { key_id: string };
    response?: string;
    attestations?: RecordedCheck[];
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

export function contractDecision(raw: string, contract: string): { receipt: ReceiptRef; doc: RecordedDecision } {
  const { id, sha256, document: doc } = JSON.parse(raw);
  if (!contract || !id || !sha256 || doc?.id !== id || doc.version !== 1 || doc.phase !== "published" ||
      !["approved", "automatic", "overridden"].includes(doc.decision) ||
      !Array.isArray(doc.interfaces) || !doc.interfaces.some((i: { contract_id: string }) => i.contract_id === contract) ||
      !Array.isArray(doc.obligations) || !doc.evidence || !(doc.evidence.rows === null || Array.isArray(doc.evidence.rows))) {
    throw new Error("This receipt does not match the selected contract.");
  }
  return { receipt: { id, sha256 }, doc };
}

export function checkStatus(s: ReleaseStatus, contract: string, ref: ReceiptRef, doc: RecordedDecision) {
  if (!contract || doc.phase !== "published" || !doc.interfaces.some((i) => i.contract_id === contract) ||
      s.receipt?.id !== ref.id || s.receipt.sha256 !== ref.sha256 || s.contract_id !== contract ||
      s.service_id !== doc.service_id || s.environment !== doc.environment || s.decision !== doc.decision ||
      s.interfaces !== doc.interfaces.length || !Number.isFinite(Date.parse(s.checked_at)) ||
      !Array.isArray(s.holds) || s.current !== (s.holds.length === 0) || (s.current && s.reassessed !== true)) {
    throw new Error("Unable to confirm status for this publication. Check the server and refresh the page.");
  }
  return s;
}

const holds: Record<string, string> = {
  superseded: "A newer contract is active",
  override: "An override bypassed review",
  unverified_publication: "Publication evidence could not be verified",
  producer_missing: "The producer is no longer registered",
  producer_changed: "The producer name or environment changed",
  producer_transferred: "The producer changed teams",
  consumer_transferred: "The consumer changed teams",
  interface_missing: "An interface is no longer registered",
  interface_changed: "An interface or compatibility policy changed",
  comparison_changed: "The current engine reached a different conclusion",
  unidentified_callers: "Observed calls have no identified consumer",
  unknown_callers: "Caller coverage is unknown",
  new_consumer: "An additional consumer requires review",
  conditions_changed: "Consumer requirements changed",
  impact_changed: "The impact on this consumer changed",
  scope_removed: "A previously required consumer is outside the current review",
};

export function explainHold(code: string) {
  return Object.hasOwn(holds, code) ? holds[code] : "Review required";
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
