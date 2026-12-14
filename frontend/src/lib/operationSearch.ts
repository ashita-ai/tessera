import type { Operation } from "./api";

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
