import type { Operation, ServiceInterface } from "./api";

export function matchingOperations(operations: Operation[], query: string) {
  const term = query.trim().toLowerCase();
  if (!term) return operations;
  const matches = (text: string) => text.toLowerCase().includes(term);
  return operations.filter((op) =>
    matches(op.key) || matches(op.path) || (op.summary && matches(op.summary)) ||
    op.request_fields?.some(matches) || op.response_fields?.some(matches) || op.status_codes?.some(matches));
}

// A matching field beyond the preview limit should still explain why the
// operation appeared. Preserve the contract's field order within each group.
export function orderedFields(fields: string[], query: string) {
  const term = query.trim().toLowerCase();
  if (!term) return fields;
  const hits: string[] = [];
  const rest: string[] = [];
  for (const field of fields) {
    (field.toLowerCase().includes(term) ? hits : rest).push(field);
  }
  return hits.concat(rest);
}

// An operation link identifies an exact key. Free text also searches fields
// and summaries. Mixing the two can bury GET /items among its subroutes.
export function operationGroups(interfaces: ServiceInterface[], query: string, exact: boolean, interfaceId?: string) {
  const groups = [];
  let matches = 0;
  let total = 0;
  for (const iface of interfaces) {
    const operations = iface.active_contract?.operations ?? [];
    total += operations.length;
    if (exact && interfaceId && iface.id !== interfaceId) continue;
    const ops = exact ? operations.filter((op) => op.key === query) : matchingOperations(operations, query);
    if (query.trim() && !ops.length) continue;
    groups.push({ iface, ops });
    matches += ops.length;
  }
  return { groups, matches, total };
}
