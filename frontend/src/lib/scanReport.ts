import type {
  ClientSnapshot, DiscoveredService, DiscoveredSpecInfo, DiscoverScanResult, ImplementationFinding, InferredDepInfo, RouteMatch,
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
    { label: "Referenced in client source but missing from its copy", ops: [...called] },
    { label: called.size ? "Other operations missing from client" : "Missing from client", ops: others },
    { label: "Only in client", ops: snapshot.extra_operations ?? [] },
  ];
}

export function snapshotChanged(snapshot: ClientSnapshot) {
  return !!(snapshot.used_missing_operations?.length || snapshot.missing_operations?.length || snapshot.extra_operations?.length);
}

export function snapshotComparison(snapshot: ClientSnapshot) {
  const shared = snapshot.matched_operations;
  const overlap = shared == null ? "" : `${shared} shared operation ${shared === 1 ? "key" : "keys"}`;
  if (shared === 0 || snapshotChanged(snapshot)) return overlap;
  return overlap ? `${overlap} · Operation lists match.` : "Operation lists match.";
}

function snapshotPriority(snapshot: ClientSnapshot) {
  return snapshot.used_missing_operations?.length ? 2 : Number(snapshotChanged(snapshot));
}

export function skipsPublication(finding: ImplementationFinding) {
  return finding.code === "INVALID_OPENAPI";
}

export function skippedContracts(result: DiscoverScanResult, service: string) {
  return (result.implementation_findings ?? []).filter((item) =>
    item.service_name === service && skipsPublication(item));
}

// Keep high-confidence problems ahead of bulk route inventories across
// service boundaries. Preserve scanner order within each category.
const findingLabels = new Map([
  ["INVALID_OPENAPI", "Invalid OpenAPI"],
  ["INVALID_PROTOBUF", "Protobuf import problem"],
  ["CALLED_ROUTE_UNDOCUMENTED", "Called route missing from OpenAPI"],
  ["RESPONSE_ENVELOPE_MISMATCH", "Response shape mismatch"],
  ["ROUTE_PREFIX_UNVERIFIED", "Unverified route prefix"],
  ["UNDOCUMENTED_ROUTE", "Undocumented route"],
]);
const findingOrder = Array.from(findingLabels.keys());

export function findingLabel(code: string) {
  return findingLabels.get(code) ?? code;
}

function findingPriority(code: string) {
  const rank = findingOrder.indexOf(code);
  return rank < 0 ? findingOrder.length : rank;
}

export interface SourceCheck extends ImplementationFinding {
  callers?: InferredDepInfo[];
}

// Match the scanner's sourceCallers rule. Match the exact producer and
// method, allowing only different names for a path parameter.
function routeKey(producer: string, operation: string) {
  return JSON.stringify([producer, operation.replace(/\{[A-Za-z_][A-Za-z0-9_]*\}/g, "{}")]);
}

function sourceChecks(findings: ImplementationFinding[], callers: InferredDepInfo[]): SourceCheck[] {
  const evidence = new Map<string, InferredDepInfo[]>();
  if (findings.some(({ code }) => code === "CALLED_ROUTE_UNDOCUMENTED")) {
    for (const edge of callers) {
      if (edge.source !== "code:http" || !edge.evidence || !edge.operation_key) continue;
      const key = routeKey(edge.producer, edge.operation_key);
      const found = evidence.get(key);
      if (found) found.push(edge);
      else evidence.set(key, [edge]);
    }
  }
  return findings.map((finding) => {
    if (finding.code !== "CALLED_ROUTE_UNDOCUMENTED" || !finding.operation) return finding;
    const matches = evidence.get(routeKey(finding.service_name, finding.operation));
    return matches ? { ...finding, callers: matches } : finding;
  }).sort((a, b) => findingPriority(a.code) - findingPriority(b.code));
}

export function checkCounts(checks: SourceCheck[]) {
  const counts = new Map<string, number>();
  for (const { code } of checks) counts.set(code, (counts.get(code) ?? 0) + 1);
  return counts;
}

export function scanSummary({ checks, snapshots }: ScanReport) {
  const byPath = new Map<string, number>();
  const invalidPaths = new Set<string>();
  const affected = new Set<string>();
  for (const check of checks) {
    const path = check.spec_path;
    if (path) byPath.set(path, (byPath.get(path) ?? 0) + 1);
    if (skipsPublication(check)) {
      if (path) invalidPaths.add(path);
      if (check.service_name) affected.add(check.service_name);
    }
  }
  return {
    byPath, invalidPaths, affected,
    changedSnapshots: snapshots.filter(snapshotChanged).length,
    usedGaps: snapshots.reduce((n, s) => n + (s.used_missing_operations?.length ?? 0), 0),
  };
}

export function contractLocation(check: SourceCheck) {
  if (!check.spec_path || !skipsPublication(check)) return check.spec_path;
  // A duplicate-key diagnostic also references the original line. Jump to
  // the parser's explicit "line N:" location where it found the duplicate.
  const line = check.message?.match(/\bline ([1-9]\d*):/i)?.[1];
  return line ? `${check.spec_path}:${line}` : check.spec_path;
}

export function checkAction(check: SourceCheck) {
  switch (check.code) {
    case "INVALID_OPENAPI":
      return /mapping key .+ already defined at line \d+/i.test(check.message)
        ? "Compare the two entries and keep a single definition for this key."
        : "";
    case "INVALID_PROTOBUF": return "Check that the imported files resolve from the scanned project.";
    case "CALLED_ROUTE_UNDOCUMENTED": return "Verify the caller and document the method and path if clients should rely on them.";
    default: return "";
  }
}

export function formatCheck(check: SourceCheck) {
  const contract = contractLocation(check);
  return [
    [findingLabel(check.code), check.service_name, check.operation].filter(Boolean).join(" · "),
    check.message,
    check.location && `Source · ${check.location}`,
    contract && `Contract · ${contract}`,
    ...(check.callers ?? []).map((edge) => `Caller · ${edge.consumer} · ${edge.evidence}`),
    checkAction(check),
  ].filter(Boolean).join("\n");
}

export function hasScanResults(result: DiscoverScanResult) {
  return !!(result.services?.length || result.specs?.length || result.dependencies?.length ||
    result.client_snapshots?.length || result.route_matches?.length || result.implementation_findings?.length);
}

export function isSnapshotLink(edge: InferredDepInfo) {
  return edge.source === "code:client-snapshot";
}

function hasOperation(edge: InferredDepInfo) {
  const operation = edge.operation_key?.trim();
  return !isSnapshotLink(edge) && !!operation && operation !== "*";
}

interface ScanReport {
  checks: SourceCheck[];
  contracts: DiscoveredSpecInfo[];
  snapshots: ClientSnapshot[];
  callers: InferredDepInfo[];
  routes: RouteMatch[];
  links: InferredDepInfo[];
  nodes: DiscoveredService[];
}

export function scanReport(result: DiscoverScanResult, query = "") {
  const links: InferredDepInfo[] = [];
  const callers: InferredDepInfo[] = [];
  for (const edge of result.dependencies ?? []) {
    (hasOperation(edge) ? callers : links).push(edge);
  }
  return filterScanReport({
    checks: sourceChecks(result.implementation_findings ?? [], callers),
    contracts: result.specs ?? [],
    snapshots: [...(result.client_snapshots ?? [])].sort((a, b) => snapshotPriority(b) - snapshotPriority(a)),
    callers, links,
    routes: result.route_matches ?? [],
    nodes: result.services ?? [],
  }, query);
}

// Build and rank the evidence once. Search only filters that prepared report.
export function filterScanReport(report: ScanReport, query: string): ScanReport {
  const term = query.trim().toLowerCase();
  if (!term) return report;
  const matches = (...fields: (string | undefined)[]) =>
    fields.some((value) => value?.toLowerCase().includes(term));
  const listMatches = (values?: string[]) => values?.some((value) => matches(value));

  const routes = report.routes
    .filter((item) => matches(item.service_name, item.operation, item.route, item.location, item.spec_path));
  const checks = report.checks
    .filter((item) => matches(item.code, findingLabel(item.code), item.location, item.message, item.operation, item.service_name, contractLocation(item)) ||
      item.callers?.some((edge) => matches(edge.consumer, edge.evidence)));
  const contracts = report.contracts.filter((spec) => matches(spec.interface_name, spec.service_name, spec.rel_path, spec.protocol));
  const snapshots = report.snapshots
    .filter((snapshot) => matches(snapshot.consumer, snapshot.producer, snapshot.rel_path, snapshot.producer_path) ||
      listMatches(snapshot.used_missing_operations) || listMatches(snapshot.missing_operations) || listMatches(snapshot.extra_operations));
  const edgeMatches = (edge: InferredDepInfo) =>
    matches(edge.consumer, edge.producer, edge.operation_key, edge.source, edge.evidence) || listMatches(edge.used_fields);
  const links = report.links.filter(edgeMatches);
  const callers = report.callers.filter(edgeMatches);
  const nodes = report.nodes.filter((node) =>
    matches(node.name, node.kind, node.language, node.root_path, node.source) ||
    Object.values(serviceNeeds(node)).some(listMatches));
  return { checks, contracts, snapshots, callers, routes, links, nodes };
}

export type ScanSection = keyof ScanReport;

export function initialSection(report: ScanReport): ScanSection {
  if (report.checks.some(skipsPublication)) return "checks";
  if (report.snapshots.some((snapshot) => snapshot.used_missing_operations?.length)) return "snapshots";
  if (report.checks.some(({ code }) => ["INVALID_PROTOBUF", "CALLED_ROUTE_UNDOCUMENTED", "RESPONSE_ENVELOPE_MISMATCH"].includes(code))) return "checks";
  if (report.snapshots.some(snapshotChanged)) return "snapshots";
  if (report.checks.length) return "checks";
  if (report.callers.length) return "callers";
  if (report.routes.length) return "routes";
  if (report.contracts.length) return "contracts";
  if (report.snapshots.length) return "snapshots";
  if (report.nodes.length) return "nodes";
  return "links";
}
