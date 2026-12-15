import type { DiscoverScanResult, ServiceGraph } from "./api";
import { contractInventory, type InventoryRoute } from "./contractInventory.ts";
import { watchTarget, type WatchTarget } from "./operationWatches.ts";
import { sourceLocation } from "./relationships.ts";

export interface ApiRow {
  provider: string;
  operation: string;
  interfaceId?: string;
  label: string;
  target: WatchTarget;
  location?: string;
  registration?: string;
  callers: InventoryRoute["callers"];
}

// Treat a registered route and its method/path match as one row. Keep
// distinct specs (including API versions) separate even for identical keys.
export function apiMap(scan: DiscoverScanResult, graph?: ServiceGraph) {
  const { routes, contracts, providers } = contractInventory(scan, graph);
  const rows: ApiRow[] = [];
  const key = (...parts: string[]) => JSON.stringify(parts);
  const linked = new Set<string>();
  const named = new Map<string, ApiRow | undefined>();
  function add(row: ApiRow) {
    rows.push(row);
    const id = key(row.provider, row.operation);
    named.set(id, named.has(id) ? undefined : row);
  }
  const ids = new Map(contracts.map(c => [key(c.service_name, c.rel_path), c.interface_id]));
  for (const route of routes) {
    const target = watchTarget(route);
    const { provider, operation, registration, location, callers } = route;
    const spec = target.spec_path;
    if (spec) linked.add(key(provider, spec, operation));
    add({ provider, operation, registration, location, callers, target,
      interfaceId: spec ? ids.get(key(provider, spec)) : undefined,
      label: spec ? "Route + spec" : route.coverage === "outside" ? "Outside OpenAPI" : "Source route" });
  }
  for (const c of contracts) {
    if (c.inferred || c.skipped || !c.interface_id) continue;
    const provider = c.service_name;
    for (const operation of c.operation_keys ?? []) {
      if (linked.has(key(provider, c.rel_path, operation))) continue;
      add({ provider, operation, interfaceId: c.interface_id, label: "Spec only", callers: [],
        target: { service: provider, operation, spec_path: c.rel_path } });
    }
  }
  // Route callers already use the scanner's path normalization. Attach
  // exact named RPC/HTTP calls to spec-only rows only with a unique owner.
  const seen = new Set<string>();
  for (const dep of scan.dependencies ?? []) {
    if (dep.source !== "code:http" && dep.source !== "code:grpc") continue;
    if (!dep.operation_key || dep.operation_key === "*" || !dep.consumer) continue;
    const row = named.get(key(dep.producer, dep.operation_key));
    const location = sourceLocation(dep.evidence);
    if (!row || row.registration || !location) continue;
    const id = key(dep.producer, dep.operation_key, dep.consumer, location);
    if (seen.has(id)) continue;
    seen.add(id);
    row.callers.push({ consumer: dep.consumer, location });
  }
  const services = new Set<string>();
  for (const row of rows) {
    services.add(row.provider);
    for (const caller of row.callers) services.add(caller.consumer);
  }
  rows.sort((a, b) => Number(!a.callers.length) - Number(!b.callers.length));
  return { rows, providers, services: [...services].sort() };
}

export function filterApi(rows: ApiRow[], service: string, query: string, called: boolean) {
  const term = query.trim().toLowerCase();
  return rows.filter(row => {
    if (service && row.provider !== service && !row.callers.some(c => c.consumer === service)) return false;
    if (called && !row.callers.length) return false;
    return !term || [row.provider, row.operation, row.registration, row.location, row.target.spec_path]
      .some(v => v?.toLowerCase().includes(term)) ||
      row.callers.some(c => c.consumer.toLowerCase().includes(term) || c.location.toLowerCase().includes(term));
  });
}
