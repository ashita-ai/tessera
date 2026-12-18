import type { CheckResult, CompatibilityMode, InterfaceSubmission, Protocol, PublishInput, ServiceInterface } from "./api";
import { parseProtoBundle } from "./protoBundle.ts";

export const contractFileTypes = ".yaml,.yml,.json,.proto,.graphql,.graphqls,.gql";

export function uploadProtocol(filename: string, spec: string): Protocol {
  const ext = filename.split(".").pop()?.toLowerCase();
  if (ext === "proto" || (ext === "json" && parseProtoBundle(spec))) return "grpc";
  if (ext === "graphql" || ext === "graphqls" || ext === "gql") return "graphql";
  return "openapi";
}

export function contractDraft(iface?: ServiceInterface) {
  const guarantees = iface?.active_contract?.guarantees;
  const original = {
    name: iface?.name ?? "",
    protocol: iface?.protocol ?? ("openapi" as Protocol),
    mode: iface?.compatibility_mode ?? ("backward" as CompatibilityMode),
    spec: iface?.active_contract?.raw_spec ?? "",
    latency: guarantees?.latency_p99_ms?.toString() ?? "",
    availability: guarantees?.availability_pct?.toString() ?? "",
    rateLimit: guarantees?.rate_limit_rps?.toString() ?? "",
    auth: guarantees?.auth_scheme ?? "",
    idempotent: guarantees?.idempotent,
  };
  return {
    ...original,
    original,
    interfaceId: iface?.id,
    baseId: iface?.active_contract?.id ?? iface?.active_contract_id ?? "",
    baseVersion: iface?.active_contract?.version,
    baseline: guarantees,
  };
}

export type ContractDraft = ReturnType<typeof contractDraft>;

export function editedInterfaces(drafts: Record<string, ContractDraft>) {
  return Object.keys(drafts).filter((id) => {
    const draft = drafts[id];
    return (Object.keys(draft.original) as (keyof typeof draft.original)[]).some((key) =>
      draft[key] !== draft.original[key]);
  });
}

export const conflictFields = {
  spec: "Contract specification",
  mode: "Compatibility mode",
  latency: "P99 latency (ms)",
  availability: "Availability (%)",
  rateLimit: "Rate limit (RPS)",
  auth: "Auth scheme",
  idempotent: "Idempotent",
} as const;

type Field = keyof typeof conflictFields;
export type DraftChoices = Partial<Record<Field, "latest" | "draft">>;

export function latestDraft(draft: ContractDraft, interfaces: ServiceInterface[]) {
  const iface = interfaces.find((item) => item.name === draft.name.trim());
  if (!draft.interfaceId && iface) {
    throw new Error("This interface was created while you were editing. Choose a new name or copy your draft and reopen the published interface.");
  }
  if (draft.interfaceId && (!iface || iface.id !== draft.interfaceId || iface.protocol !== draft.protocol)) {
    throw new Error("The original interface is no longer available. Copy your draft and refresh the service before continuing.");
  }
  const contract = iface?.active_contract;
  if ((iface?.active_contract_id && iface.active_contract_id !== contract?.id) ||
      (draft.baseId && !contract) || (contract && (!contract.id || !contract.raw_spec))) {
    throw new Error("Could not load the complete active contract. Your draft is intact. Try again.");
  }
  return contractDraft(iface);
}

function comparable(field: Field, value: ContractDraft[Field]) {
  if (field === "latency" || field === "availability" || field === "rateLimit") {
    return value === "" ? undefined : Number(value);
  }
  return field === "auth" ? String(value).trim() : value;
}

// Start with the full latest snapshot, including guarantees the editor never
// displays. Apply only edits relative to the original version. Specifications
// are opaque: replacing a concurrent edit requires an explicit choice.
export function mergeDraft(draft: ContractDraft, latest: ContractDraft, choices: DraftChoices = {}) {
  const merged = { ...latest, name: draft.name, protocol: draft.protocol };
  const conflicts: Field[] = [];
  function merge<K extends Field>(key: K) {
    const original = comparable(key, draft.original[key]);
    const mine = comparable(key, draft[key]);
    const current = comparable(key, latest[key]);
    if (mine === original || mine === current) return;
    if (current !== original) {
      conflicts.push(key);
      if (choices[key] !== "draft") return;
    }
    merged[key] = draft[key];
  }
  for (const field of Object.keys(conflictFields) as Field[]) merge(field);
  return { conflicts, resolved: conflicts.every((key) => choices[key]) ? merged : undefined };
}

export function toSubmission(draft: ContractDraft): InterfaceSubmission {
  // A submission replaces the entire guarantees object. Keep fields this form
  // does not edit, including explicit false, zero and custom guarantees.
  const guarantees = { ...draft.baseline };
  if (draft.latency) guarantees.latency_p99_ms = Number(draft.latency);
  else delete guarantees.latency_p99_ms;
  if (draft.availability) guarantees.availability_pct = Number(draft.availability);
  else delete guarantees.availability_pct;
  if (draft.rateLimit) guarantees.rate_limit_rps = Number(draft.rateLimit);
  else delete guarantees.rate_limit_rps;
  if (draft.auth !== draft.original.auth) {
    if (draft.auth.trim()) guarantees.auth_scheme = draft.auth.trim();
    else delete guarantees.auth_scheme;
  }
  if (draft.idempotent != null) guarantees.idempotent = draft.idempotent;

  return {
    expected_contract_id: draft.baseId,
    interface_name: draft.name.trim(),
    protocol: draft.protocol,
    compatibility_mode: draft.mode,
    raw_spec: draft.spec,
    guarantees: Object.keys(guarantees).length ? guarantees : undefined,
  };
}

export function checkRequest(draft: ContractDraft, metadata: { title: string; sourceRef: string }) {
  const submission = toSubmission(draft);
  const input: PublishInput = {
    title: metadata.title.trim() || `Update ${submission.interface_name} (${submission.protocol})`,
    source_ref: metadata.sourceRef.trim() || undefined,
    actor: "web-ui",
    actor_type: "human",
    interfaces: [submission],
  };
  return { draft, metadata, input };
}

type CheckRequest = ReturnType<typeof checkRequest>;

export function currentRequest(request: CheckRequest, checked?: CheckRequest) {
  return checked?.draft === request.draft && checked.metadata === request.metadata;
}

export function checkedPublishInput(request: CheckRequest, checked?: CheckRequest, result?: CheckResult) {
  // Reuse the exact checked body, including the contract ID fetched on
  // recheck. Never authorize a new edit with a delayed response.
  if (!checked || !currentRequest(request, checked) || !result?.check_token?.trim()) return;
  return { ...checked.input, check_token: result.check_token };
}

export function publishDecision(result: CheckResult, mode: CompatibilityMode) {
  const change = result.changes[0];
  if (change?.current_version && !change.diff.changes?.length) {
    return { badge: "No changes", summary: "This draft matches the active contract.", action: null, tone: "neutral" };
  }
  const { summary } = result;
  if (result.requires_proposal) {
    if (!result.changes.some((item) => item.diff.is_breaking)) {
      return { badge: "Consumer approval required", summary, action: "Open Consumer Review", tone: "warning" };
    }
    return { badge: "Requires review", summary, action: "Open Breaking ChangeSet", tone: "danger" };
  }
  if (result.missing_baselines?.length) {
    return { badge: "First publication", summary, action: "Publish First Contract", tone: "warning" };
  }
  if (mode === "none") {
    return {
      badge: "Checks disabled",
      summary: "This version will publish without compatibility checks or consumer review.",
      action: "Publish Without Checks",
      tone: "warning",
    };
  }
  if (change?.diff.is_breaking) {
    return { badge: "Breaking change", summary, action: "Publish Breaking Change", tone: "danger" };
  }
  return { badge: "No blockers", summary, action: "Publish Contract", tone: "success" };
}
