import type { api, DriftFinding, ServiceDependency } from "./api";

type PromotionRequest = Parameters<typeof api.promoteEdge>[0];
export type Promote = (request: PromotionRequest) => void;
type Promotion =
  | { status: "covered" | "blocked"; message: string }
  | { status: "available"; request: PromotionRequest };

// The API resolves route templates and interface coverage. Reconstructing
// those rules from the visible rows could offer a duplicate declaration.
export function promotionFor(item: ServiceDependency | DriftFinding): Promotion | undefined {
  if ("source" in item) {
    if (item.source !== "otlp") return;
    if (item.declaration_id) return { status: "covered", message: "Already declared" };
  } else if (item.kind !== "undeclared_consumer") return;

  if (item.promotion_issue) return { status: "blocked", message: item.promotion_issue };
  if (!item.consumer_service_id) return;
  const operation = item.operation_key?.trim();
  if (!operation || operation === "*") {
    return { status: "blocked", message: "Operation unknown. Declare the operations used by the calling service." };
  }
  return {
    status: "available",
    request: {
      consumer_service_id: item.consumer_service_id,
      producer_service_id: "source" in item ? item.producer_service_id : item.service_id,
      ...(item.interface_id && { interface_id: item.interface_id }),
      operation_key: operation,
    },
  };
}

// Only display a scanner location. Infrastructure and environment evidence
// can contain credentials and must stay out of the rendered and searchable text.
export function sourceLocation(site?: string) {
  if (typeof site !== "string" || !site || site.length > 4096) return;
  if (!/^[\p{L}\p{N}_.+ ()[\]/-]+\.(?:go|tsx?|jsx?|[mc]js|py|java):[1-9]\d*$/iu.test(site)) return;
  if (site.split("/").some((part) => !part || part === "." || part === "..")) return;
  return site;
}

export function relationship(
  dep: ServiceDependency, direction: "upstream" | "downstream",
  serviceNames: ReadonlyMap<string, string>, interfaceNames: ReadonlyMap<string, string>,
) {
  const upstream = direction === "upstream";
  const peerId = upstream ? dep.producer_service_id : dep.consumer_service_id;
  const peerName = (upstream ? dep.producer_service_name : dep.consumer_service_name) ||
    serviceNames.get(peerId) || peerId.slice(0, 8);
  const scope = dep.interface_id
    ? dep.interface_name || interfaceNames.get(dep.interface_id) || dep.interface_id
    : dep.source === "declared" ? "All matching interfaces" : undefined;
  const operation = dep.operation_key && dep.operation_key !== "*" ? dep.operation_key
    : dep.source === "declared" ? "All operations (*)" : "Operation unknown";
  const allFields = dep.source === "declared" && !dep.used_fields?.length ? "All response fields" : undefined;
  return { dep, peerId, peerName, operation, scope, site: dep.source === "static" ? sourceLocation(dep.call_site) : undefined, allFields, promotion: promotionFor(dep) };
}

export type Relationship = ReturnType<typeof relationship>;

// Keep this lookup separate from free-text search. GET /items/7 may be
// evidence for a template, but GET /items/70 is never evidence for /items/7.
// Only the server can resolve an observed path to a contract operation.
export function operationCallers(
  downstream: ServiceDependency[], key: string, interfaces: ReadonlyMap<string, string>, interfaceId?: string,
) {
  const callers = new Map<string, Relationship[]>();
  if (!key || key === "*") return callers;
  const services = new Map<string, string>();
  for (const dep of downstream) {
    if (dep.status === "rejected" || dep.status === "stale") continue;
    if (interfaceId && dep.interface_id && dep.interface_id !== interfaceId) continue;
    const operation = dep.source === "otlp" ? dep.contract_operation_key : dep.operation_key;
    // A wildcard on a different interface cannot cover this operation.
    // With no matching published contract, retain only exact evidence.
    const coversAll = dep.source === "declared" && dep.operation_key === "*" && dep.status === "active" &&
      (dep.interface_id ? interfaces.has(dep.interface_id) : interfaces.size > 0);
    if (operation !== key && !coversAll) continue;
    const rows = callers.get(dep.consumer_service_id) ?? [];
    rows.push(relationship(dep, "downstream", services, interfaces));
    callers.set(dep.consumer_service_id, rows);
  }
  return callers;
}

export function matchingRelationships(rows: Relationship[], query: string, dependencyId?: string) {
  if (dependencyId) return rows.filter(({ dep }) => dep.id === dependencyId);
  const term = query.trim().toLowerCase();
  if (!term) return rows;
  return rows.filter(({ dep, peerName, operation, scope, site, allFields, promotion }) =>
    [peerName, operation, dep.operation_key, scope, dep.interface_id, dep.source, site, allFields,
      promotion?.status === "available" ? undefined : promotion?.message, ...(dep.used_fields ?? [])]
      .some((value) => value?.toLowerCase().includes(term)));
}

// Only put known source operations in shareable links. Observed paths
// and manually entered keys can contain identifiers or query values.
export function providerOperation(dep: ServiceDependency) {
  const key = dep.contract_operation_key || dep.operation_key;
  if (!key || key === "*" || (dep.source === "otlp" && !dep.contract_operation_key)) return;
  const path = `/services/${encodeURIComponent(dep.producer_service_id)}`;
  if (dep.source === "static" && key.length <= 200 && !/[?#]/.test(key) && !dep.interface_id) {
    return { to: path + "?operation=" + encodeURIComponent(key) };
  }
  return { to: path, state: { operationQuery: key, interfaceId: dep.interface_id } };
}
