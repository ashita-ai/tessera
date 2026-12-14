import type {
  ClientSnapshot, DiscoveredService, DiscoverScanResult, ImplementationFinding, InferredDepInfo,
} from "./api";

export function serviceNeeds(svc: DiscoveredService) {
  const rn = svc.runtime_needs;
  return {
    "Kubernetes Services": svc.service_aliases ?? [],
    Routes: svc.exposed_routes?.length ? svc.exposed_routes : (rn?.exposed_routes ?? []),
    Databases: svc.databases?.length ? svc.databases : (rn?.databases ?? []),
    Queues: svc.queues?.length ? svc.queues : (rn?.queues ?? []),
    "External APIs": svc.external_apis?.length ? svc.external_apis : (rn?.external_apis ?? []),
    Environment: svc.env_vars?.length ? svc.env_vars : (rn?.env_vars ?? []),
    Contributors: svc.inferred_owners?.length ? svc.inferred_owners : (rn?.inferred_owners ?? []),
  };
}

export function snapshotGaps(snapshot: ClientSnapshot) {
  const called = new Set(snapshot.used_missing_operations ?? []);
  const others = (snapshot.missing_operations ?? []).filter((op) => !called.has(op));
  return [
    { label: "Called by this client but missing from its copy", ops: [...called] },
    { label: called.size ? "Other operations missing from client" : "Missing from client", ops: others },
    { label: "Only in client", ops: snapshot.extra_operations ?? [] },
  ];
}

export function snapshotChanged(snapshot: ClientSnapshot) {
  return !!(snapshot.missing_operations?.length || snapshot.extra_operations?.length);
}

export function skipsPublication(finding: ImplementationFinding) {
  return finding.code === "INVALID_OPENAPI";
}

export function findingLabel(code: string) {
  switch (code) {
    case "INVALID_OPENAPI": return "Invalid OpenAPI";
    case "CALLED_ROUTE_UNDOCUMENTED": return "Called route missing from OpenAPI";
    case "UNDOCUMENTED_ROUTE": return "Undocumented route";
    case "RESPONSE_ENVELOPE_MISMATCH": return "Response shape mismatch";
    case "ROUTE_PREFIX_UNVERIFIED": return "Unverified route prefix";
    default: return code;
  }
}

export function hasScanResults(result: DiscoverScanResult) {
  return !!(result.services?.length || result.specs?.length || result.dependencies?.length ||
    result.client_snapshots?.length || result.route_matches?.length || result.implementation_findings?.length);
}

function hasOperation(edge: InferredDepInfo) {
  const operation = edge.operation_key?.trim();
  return !!operation && operation !== "*";
}

export function scanReport(result: DiscoverScanResult, query = "") {
  const term = query.trim().toLowerCase();
  const matches = (...fields: (string | undefined)[]) =>
    !term || fields.some((value) => value?.toLowerCase().includes(term));
  const listMatches = (values?: string[]) => values?.some((value) => matches(value));

  const routes = (result.route_matches ?? [])
    .filter((item) => matches(item.service_name, item.operation, item.route, item.location, item.spec_path));
  const checks = (result.implementation_findings ?? [])
    .filter((item) => matches(item.code, findingLabel(item.code), item.location, item.message, item.operation, item.service_name, item.spec_path))
    .sort((a, b) => Number(skipsPublication(b)) - Number(skipsPublication(a)));
  const contracts = (result.specs ?? []).filter((spec) => matches(spec.interface_name, spec.service_name, spec.rel_path, spec.protocol));
  const snapshots = (result.client_snapshots ?? [])
    .filter((snapshot) => matches(snapshot.consumer, snapshot.producer, snapshot.rel_path, snapshot.producer_path) ||
      listMatches(snapshot.missing_operations) || listMatches(snapshot.extra_operations))
    .sort((a, b) => Number(snapshotChanged(b)) - Number(snapshotChanged(a)));
  const links: InferredDepInfo[] = [];
  const callers: InferredDepInfo[] = [];
  for (const edge of result.dependencies ?? []) {
    if (matches(edge.consumer, edge.producer, edge.operation_key, edge.source, edge.evidence) || listMatches(edge.used_fields)) {
      (hasOperation(edge) ? callers : links).push(edge);
    }
  }
  const nodes = (result.services ?? []).filter((node) =>
    matches(node.name, node.kind, node.language, node.root_path, node.source) ||
    Object.values(serviceNeeds(node)).some(listMatches));
  return { checks, contracts, snapshots, callers, routes, links, nodes };
}

export type ScanSection = keyof ReturnType<typeof scanReport>;

export function initialSection(report: ReturnType<typeof scanReport>): ScanSection {
  if (report.checks.some(skipsPublication)) return "checks";
  if (report.snapshots.some(snapshotChanged)) return "snapshots";
  if (report.checks.length) return "checks";
  if (report.callers.length) return "callers";
  if (report.routes.length) return "routes";
  if (report.contracts.length) return "contracts";
  if (report.snapshots.length) return "snapshots";
  if (report.nodes.length) return "nodes";
  return "links";
}
