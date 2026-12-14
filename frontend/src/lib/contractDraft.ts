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
  return {
    name: iface?.name ?? "",
    protocol: iface?.protocol ?? ("openapi" as Protocol),
    mode: iface?.compatibility_mode ?? ("backward" as CompatibilityMode),
    spec: iface?.active_contract?.raw_spec ?? "",
    baseId: iface?.active_contract?.id ?? iface?.active_contract_id ?? "",
    baseVersion: iface?.active_contract?.version,
    latency: guarantees?.latency_p99_ms?.toString() ?? "",
    availability: guarantees?.availability_pct?.toString() ?? "",
    rateLimit: guarantees?.rate_limit_rps?.toString() ?? "",
    auth: guarantees?.auth_scheme ?? "",
    idempotent: guarantees?.idempotent ?? false,
    baseline: guarantees,
  };
}

export type ContractDraft = ReturnType<typeof contractDraft>;

export function editedInterfaces(drafts: Record<string, ContractDraft>, interfaces: ServiceInterface[]) {
  return Object.keys(drafts).filter((id) => {
    const original = contractDraft(interfaces.find((iface) => iface.id === id));
    return (Object.keys(original) as (keyof ContractDraft)[]).some((key) =>
      key !== "baseline" && drafts[id][key] !== original[key]);
  });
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
  if (draft.auth.trim()) guarantees.auth_scheme = draft.auth.trim();
  else delete guarantees.auth_scheme;
  if (draft.idempotent || draft.baseline?.idempotent != null) guarantees.idempotent = draft.idempotent;

  return {
    expected_contract_id: draft.baseId,
    interface_name: draft.name.trim(),
    protocol: draft.protocol,
    compatibility_mode: draft.mode,
    raw_spec: draft.spec,
    guarantees: Object.keys(guarantees).length ? guarantees : undefined,
  };
}

export function checkRequest(draft: PublishInput, latest = false) {
  // Rechecking is an explicit request to compare the preserved draft to
  // the current active contract. Publication still requires the new check token.
  const input = latest ? {
    ...draft,
    interfaces: draft.interfaces.map((entry) => ({ ...entry, expected_contract_id: undefined })),
  } : draft;
  return { draft, input, latest };
}

export function checkedPublishInput(
  draft: PublishInput,
  check: ReturnType<typeof checkRequest> | undefined,
  result: CheckResult | undefined,
) {
  // The editor replaces its immutable payload on every edit, including
  // switching interfaces. A delayed check cannot authorize another draft.
  if (check?.draft !== draft || !result?.check_token?.trim()) return;
  return { ...check.input, check_token: result.check_token };
}

export function publishDecision(result: CheckResult, mode: CompatibilityMode) {
  const change = result.changes[0];
  if (change?.current_version && !change.diff.changes?.length) {
    return { badge: "No changes", summary: "This draft matches the active contract.", action: null, tone: "neutral" };
  }
  const { summary } = result;
  if (result.requires_proposal) {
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
