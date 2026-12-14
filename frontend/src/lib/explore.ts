import { api, type DriftReport, type ExploreSession, type GraphNode, type HealthResponse, type ServiceGraph, type StatsResponse } from "./api.ts";
import type { MapTraffic } from "./traceSetup";

// The shell refreshes health for the status badge. Subscribe to that result
// without issuing another request or flashing a deployment label on startup.
export const cachedHealthQuery = { queryKey: ["health"], queryFn: api.health, enabled: false };

// The scanner supplies an environment for lookup even when the input is
// just an API file. A preview establishes no deployment environment.
export function serviceContext(health: HealthResponse | undefined, environment: string) {
  if (!health) return;
  if (!health.explore) return environment;
  if (health.explore.review_head) return `Git snapshot · ${health.explore.review_head.slice(0, 12)}`;
  return health.explore.source === "workspace" ? "Local workspace" : "Local preview";
}

// A new Explore session can reuse the same port, path and project name.
// Load the snapshot once per dialog and drop it on close.
export const initialScanQuery = {
  queryKey: ["explore", "scan"],
  queryFn: ({ signal }: { signal: AbortSignal }) => api.exploreScan(signal),
  refetchOnMount: "always" as const,
  gcTime: 0,
};

export function exploreCounts({ services, contracts, dependencies, route_match_count }: ExploreSession) {
  const parts = [
    countLabel(services, "node"),
    countLabel(contracts, "contract"),
    `${dependencies} ${dependencies === 1 ? "dependency" : "dependencies"}`,
  ];
  if (route_match_count) parts.push(`${countLabel(route_match_count, "source route")} matched to OpenAPI`);
  return parts.join(" · ");
}

interface OverviewData {
  stats?: StatsResponse;
  nodes: GraphNode[];
  traffic?: MapTraffic;
  teamFilter: string;
  drift?: DriftReport;
  pendingCount: number;
}

export function overviewCounts({ stats, nodes, traffic, teamFilter, drift, pendingCount }: OverviewData) {
  // Keep totals global on team-filtered maps. A complete Explore graph
  // updates with each trace refresh, even if the stats snapshot is older.
  const fullMap = traffic && !teamFilter;
  return {
    services: fullMap ? nodes.length : stats?.services ?? nodes.length,
    activeContracts: stats?.active_contracts ?? "—",
    pendingChangeSets: stats?.pending_changesets ?? pendingCount,
    driftAlerts: drift?.findings?.length ?? stats?.drift_findings ?? 0,
    serverRequests: fullMap ? traffic.serverRequests :
      stats?.observed_calls ?? nodes.reduce((sum, node) => sum + (node.observed_calls ?? 0), 0),
  };
}

interface ExploreRow {
  node: GraphNode;
  path: string;
  detail?: string;
}

export interface ExploreGroup {
  title: string;
  rows: ExploreRow[];
}

function countLabel(count: number, noun: string) {
  return `${count} ${noun}${count === 1 ? "" : "s"}`;
}

function nodeRow(node: GraphNode): ExploreRow {
  let detail;
  if (node.operation_count) detail = countLabel(node.operation_count, "operation");
  else if (node.interface_count) detail = countLabel(node.interface_count, "interface");
  else if (node.needs_count) detail = countLabel(node.needs_count, "runtime need");
  return { node, path: `/services/${encodeURIComponent(node.id)}`, detail };
}

interface ExampleCall {
  provider: string;
  operation: string;
}

function preferExample(previous: ExampleCall | undefined, operation: string, provider: string) {
  if (!previous) return true;
  if (operation.length !== previous.operation.length) return operation.length < previous.operation.length;
  return operation === previous.operation ? provider < previous.provider : operation < previous.operation;
}

// Rank direct relationships on the current map. Multiple operations or
// observations of a single caller/provider pair count as one connection.
export function exploreNavigation({ nodes, edges }: ServiceGraph, source?: ExploreSession["source"]) {
  // A workspace can link a client to a provider from a bundled specification
  // alone. Only named operations can provide a specific call to inspect.
  const consumerLabel = source === "workspace" ? "consumer" : "caller";
  const index = new Map(nodes.map((node) => [node.id, {
    node, providers: new Set<string>(), callers: new Set<string>(),
  }]));
  const examples = new Map<string, ExampleCall>();
  let edgeCalls = 0;
  for (const edge of edges) {
    const caller = index.get(edge.consumer_id);
    const provider = index.get(edge.producer_id);
    if (!caller || !provider || caller === provider) continue;
    edgeCalls += edge.total_calls ?? 0;
    caller.providers.add(provider.node.id);
    provider.callers.add(caller.node.id);
    // Prefer a specific source call for the first inspection. Keep probes,
    // wildcard hints and observed request paths out of the navigation URL.
    for (const op of edge.operations ?? []) {
      const key = op.operation_key;
      if (op.source !== "static" || !key || key === "*" || key.length > 200 ||
        /^GET \/(healthz?|readyz?|livez?|metrics)$/.test(key)) continue;
      if (preferExample(examples.get(edge.consumer_id), key, provider.node.name)) {
        examples.set(edge.consumer_id, { provider: provider.node.name, operation: key });
      }
    }
  }
  const entries = [...index.values()];
  const ranked = (by: "providers" | "callers") => entries
    .filter((entry) => entry[by].size)
    .sort((a, b) => b[by].size - a[by].size || a.node.name.localeCompare(b.node.name))
    .map((entry) => {
      return {
        node: entry.node,
        path: `/services/${encodeURIComponent(entry.node.id)}?tab=dependencies`,
        detail: countLabel(entry[by].size, by === "providers" ? "provider" : consumerLabel),
      };
    });

  const callers = ranked("providers");
  const groups: ExploreGroup[] = [];
  const inventory = [...nodes].sort((a, b) =>
    (b.operation_count ?? 0) - (a.operation_count ?? 0) ||
    (b.interface_count ?? 0) - (a.interface_count ?? 0) ||
    (b.needs_count ?? 0) - (a.needs_count ?? 0) || a.name.localeCompare(b.name));
  const isolated = inventory.filter((node) => {
    const entry = index.get(node.id)!;
    return !entry.callers.size && !entry.providers.size;
  });
  if (callers.length) {
    groups.push({ title: `Mapped ${consumerLabel}s`, rows: callers });
    const providers = ranked("callers");
    const shared = providers.filter(({ node }) => index.get(node.id)!.callers.size > 1);
    groups.push(shared.length
      ? { title: "Shared providers", rows: shared }
      : { title: "Mapped providers", rows: providers });
    if (isolated.length) {
      groups.push({ title: "Unlinked nodes", rows: isolated.map(nodeRow) });
    } else {
      const interfaces = inventory.filter((node) => node.interface_count > 0);
      if (interfaces.length) groups.push({ title: "Nodes with interfaces", rows: interfaces.map(nodeRow) });
    }
  } else {
    for (const [kind, label] of Object.entries({
      service: "services", database: "databases", queue: "queues", external: "external APIs",
    })) {
      const rows = inventory.filter((node) => (node.kind || "service") === kind).map(nodeRow);
      if (rows.length) groups.push({ title: `Unlinked ${label}`, rows });
    }
  }

  const first = callers.find(({ node }) => examples.has(node.id)) ?? groups[0]?.rows[0];
  const example = first && examples.get(first.node.id);
  const target = example ? {
    path: first.path + "&operation=" + encodeURIComponent(example.operation),
    label: `Follow ${first.node.name} → ${example.provider}`,
    operation: example.operation,
  } : first ? {
    path: first.path,
    label: callers.length ? `Inspect dependencies for ${first.node.name}`
      : first.node.interface_count ? `Inspect interfaces for ${first.node.name}`
      : `Inspect ${first.node.name}`,
  } : null;
  // Server spans can lack a known caller. Client spans can map a dependency
  // (for example, a database) without a corresponding server span.
  const serverRequests = nodes.reduce((sum, node) => sum + (node.observed_calls ?? 0), 0);
  return { groups, target, traffic: { serverRequests, edgeCalls }, hasLinks: callers.length > 0 };
}

export function missingLinksHint(source: ExploreSession["source"]) {
  if (source === "workspace") {
    return "Include the client source alongside the provider API, or connect local traces to find calls.";
  }
  return source === "kubernetes"
    ? "Include Services with matching pod selectors and literal hostnames in workload environment variables."
    : "Scan the directory containing both callers and providers, or register a dependency from the calling service.";
}

export function emptyScanHint(source: ExploreSession["source"]) {
  switch (source) {
    case "workspace":
      return "Run tessera explore with a supported API file or a directory containing service code.";
    case "kubernetes":
      return "Render the chart first, then preview a manifest containing Deployments, StatefulSets, DaemonSets or Services.";
    case "repository":
      return "Run tessera explore . from a directory containing service source code, API specifications or a Compose file.";
  }
}
