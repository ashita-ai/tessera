import type { ExploreSession, ServiceGraph } from "./api";

export function exploreCounts({ services, contracts, dependencies }: ExploreSession) {
  return [
    `${services} ${services === 1 ? "node" : "nodes"}`,
    `${contracts} ${contracts === 1 ? "contract" : "contracts"}`,
    `${dependencies} ${dependencies === 1 ? "dependency" : "dependencies"}`,
  ].join(" · ");
}

// Use current, visible nodes for navigation. The initial scan counts stay
// fixed even as the user filters the map or edits the in-memory session.
export function exploreTarget({ nodes, edges }: ServiceGraph) {
  const services = nodes.filter((node) => !node.kind || node.kind === "service");
  const callers = new Set(edges.map((edge) => edge.consumer_id));
  const caller = services.find((node) => callers.has(node.id));
  const provider = services.find((node) => node.interface_count > 0);
  const target = caller ?? provider ?? services[0] ?? nodes[0];
  if (!target) return null;
  const path = `/services/${encodeURIComponent(target.id)}`;
  if (caller) return { path: path + "?tab=dependencies", label: `Inspect dependencies for ${target.name}` };
  if (provider) return { path, label: `Inspect interfaces for ${target.name}` };
  return { path, label: `Inspect ${target.name}` };
}

export function missingLinksHint(source: ExploreSession["source"]) {
  return source === "kubernetes"
    ? "Include Services with matching pod selectors and literal hostnames in workload environment variables."
    : "Scan the directory containing both callers and providers, or register a dependency from the calling service.";
}
