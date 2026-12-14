import type { ServiceDependency, ServiceInterface } from "./api";

export function dependencyOperations(interfaces: ServiceInterface[]) {
  const operations = new Map<string, { interfaces: string[]; fields: Set<string> }>();
  for (const iface of interfaces) {
    for (const op of iface.active_contract?.operations ?? []) {
      if (!op.key || op.key === "*") continue;
      const entry = operations.get(op.key) ?? { interfaces: [], fields: new Set<string>() };
      entry.interfaces.push(iface.name);
      for (const field of op.response_fields ?? []) entry.fields.add(field);
      operations.set(op.key, entry);
    }
  }
  return operations;
}

export function declaredDependency(
  dependencies: ServiceDependency[], consumerId: string, producerId: string, key: string,
  interfaceId = "",
) {
  return dependencies.find((dep) => dep.source === "declared" &&
    dep.consumer_service_id === consumerId && dep.producer_service_id === producerId &&
    dep.operation_key === key && (dep.interface_id ?? "") === interfaceId);
}

export function dependencyDraft(
  consumerId: string, producerId: string, operation: string,
  operations: ReturnType<typeof dependencyOperations>, fields: string, interfaceId = "",
) {
  const key = operation.trim();
  if (!consumerId || !producerId || consumerId === producerId || !key) return null;
  if (key !== "*" && operations.size && !operations.has(key)) return null;

  // Omission preserves the previous projection. Only a deliberately blank
  // input should restore coverage, never an empty item or stray delimiter.
  const names = fields.trim() ? fields.split(",").map((field) => field.trim()) : [];
  if (names.includes("")) return null;
  return {
    consumer_service_id: consumerId,
    producer_service_id: producerId,
    ...(interfaceId && { interface_id: interfaceId }),
    operation_key: key,
    source: "declared" as const,
    used_fields: [...new Set(names)],
  };
}
