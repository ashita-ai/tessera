import type { ClientSnapshot, DiscoverScanResult, GraphNode, ServiceGraph } from "./api";
import { sourceLocation } from "./relationships.ts";
import { serviceNeeds, skipsPublication } from "./scanReport.ts";

export type Coverage = "matched" | "outside" | "unverified";

export interface InventoryRoute {
  provider: string;
  registration: string;
  operation: string;
  location?: string;
  spec?: string;
  coverage: Coverage;
  callers: { consumer: string; location: string }[];
}

function pair(provider: string, key: string) {
  return JSON.stringify([provider, key]);
}

// Mirror discovery.routeShape. Parameter names may differ, but a method,
// literal segment or mount prefix cannot be dropped to manufacture a match.
function shape(provider: string, registration: string) {
  return pair(provider, registration.replace(/\{[A-Za-z_][A-Za-z0-9_]*\}/g, "{}"));
}

function sourceRoutes(scan: DiscoverScanResult) {
  const routes = new Map<string, InventoryRoute>();
  for (const service of scan.services ?? []) {
    for (const registration of serviceNeeds(service).Routes) {
      if (!/^[A-Z]+ \//.test(registration)) continue;
      routes.set(pair(service.name, registration), {
        provider: service.name, registration, operation: registration, coverage: "unverified", callers: [],
        location: service.runtime_needs?.route_locations?.[registration],
      });
    }
  }
  // Only the scanner can say a route falls outside the provider's documents.
  // Several interfaces can cover a registration without a unique match.
  for (const finding of scan.implementation_findings ?? []) {
    if (!finding.operation || !["CALLED_ROUTE_UNDOCUMENTED", "UNDOCUMENTED_ROUTE"].includes(finding.code)) continue;
    routes.set(pair(finding.service_name, finding.operation), {
      provider: finding.service_name, registration: finding.operation, operation: finding.operation,
      coverage: "outside", location: finding.location, spec: finding.spec_path, callers: [],
    });
  }
  for (const match of scan.route_matches ?? []) {
    routes.set(pair(match.service_name, match.route), {
      provider: match.service_name, registration: match.route, operation: match.operation,
      coverage: "matched", location: match.location, spec: match.spec_path, callers: [],
    });
  }

  const unique = new Map<string, InventoryRoute | undefined>();
  for (const route of routes.values()) {
    const key = shape(route.provider, route.registration);
    unique.set(key, unique.has(key) ? undefined : route);
  }
  const seen = new Set<string>();
  for (const dep of scan.dependencies ?? []) {
    if (dep.source !== "code:http" || !dep.consumer || !dep.operation_key || dep.operation_key === "*") continue;
    const location = sourceLocation(dep.evidence);
    if (!location) continue;
    const route = routes.get(pair(dep.producer, dep.operation_key)) ?? unique.get(shape(dep.producer, dep.operation_key));
    if (!route) continue;
    const key = JSON.stringify([route.provider, route.registration, dep.consumer, location]);
    if (seen.has(key)) continue;
    seen.add(key);
    route.callers.push({ consumer: dep.consumer, location });
  }

  const rank = { outside: 0, matched: 1, unverified: 2 };
  return [...routes.values()].sort((a, b) =>
    Number(!a.callers.length) - Number(!b.callers.length) || rank[a.coverage] - rank[b.coverage] ||
    a.provider.localeCompare(b.provider) || a.registration.localeCompare(b.registration));
}

export function contractInventory(scan: DiscoverScanResult, graph?: ServiceGraph) {
  const providers = new Map<string, GraphNode | undefined>();
  for (const node of graph?.nodes ?? []) {
    if (node.kind && node.kind !== "service") continue;
    providers.set(node.name, providers.has(node.name) ? undefined : node);
  }
  const routes = sourceRoutes(scan);
  const counts = { outside: 0, matched: 0, unverified: 0, withCallers: 0, outsideWithCallers: 0 };
  const matches = new Map<string, number>();
  for (const route of routes) {
    counts[route.coverage]++;
    if (route.callers.length) {
      counts.withCallers++;
      if (route.coverage === "outside") counts.outsideWithCallers++;
    }
    if (route.coverage === "matched" && route.spec) {
      const key = pair(route.provider, route.spec);
      matches.set(key, (matches.get(key) ?? 0) + 1);
    }
  }

  const copies = new Map<string, ClientSnapshot[]>();
  for (const copy of scan.client_snapshots ?? []) {
    const key = pair(copy.producer, copy.producer_path);
    const list = copies.get(key) ?? [];
    list.push(copy);
    copies.set(key, list);
  }
  const checks = (scan.implementation_findings ?? []).filter(({ code }) =>
    code !== "CALLED_ROUTE_UNDOCUMENTED" && code !== "UNDOCUMENTED_ROUTE");
  const skipped = new Set(checks.filter(skipsPublication).map(c => pair(c.service_name, c.spec_path ?? "")));
  const contracts = (scan.specs ?? []).map(spec => {
    const key = pair(spec.service_name, spec.rel_path);
    return {
      ...spec, provider: providers.get(spec.service_name), skipped: skipped.has(key),
      inferred: spec.rel_path.startsWith("inferred:"), matched: matches.get(key) ?? 0,
      copies: copies.get(key) ?? [],
    };
  }).sort((a, b) => Number(a.inferred) - Number(b.inferred) ||
    a.service_name.localeCompare(b.service_name) || a.rel_path.localeCompare(b.rel_path));
  return { contracts, checks, routes, counts, providers };
}

export function filterInventoryRoutes(routes: InventoryRoute[], query: string, coverage: Coverage | "all", withCallers: boolean) {
  const term = query.trim().toLowerCase();
  return routes.filter(route => {
    if (coverage !== "all" && route.coverage !== coverage) return false;
    if (withCallers && !route.callers.length) return false;
    return !term || [route.provider, route.operation, route.registration, route.location, route.spec]
      .some(s => s?.toLowerCase().includes(term)) ||
      route.callers.some(c => c.consumer.toLowerCase().includes(term) || c.location.toLowerCase().includes(term));
  });
}
