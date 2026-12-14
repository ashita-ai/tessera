import type { CompatibilityMode, InterfaceSubmission, Protocol, ServiceInterface } from "./api";

export function contractDraft(iface?: ServiceInterface) {
  const guarantees = iface?.active_contract?.guarantees;
  return {
    name: iface?.name ?? "",
    protocol: iface?.protocol ?? ("openapi" as Protocol),
    mode: iface?.compatibility_mode ?? ("backward" as CompatibilityMode),
    spec: iface?.active_contract?.raw_spec ?? "",
    latency: guarantees?.latency_p99_ms?.toString() ?? "",
    availability: guarantees?.availability_pct?.toString() ?? "",
    rateLimit: guarantees?.rate_limit_rps?.toString() ?? "",
    auth: guarantees?.auth_scheme ?? "",
    idempotent: guarantees?.idempotent ?? false,
    baseline: guarantees,
  };
}

export type ContractDraft = ReturnType<typeof contractDraft>;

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
    interface_name: draft.name.trim(),
    protocol: draft.protocol,
    compatibility_mode: draft.mode,
    raw_spec: draft.spec,
    guarantees: Object.keys(guarantees).length ? guarantees : undefined,
  };
}
