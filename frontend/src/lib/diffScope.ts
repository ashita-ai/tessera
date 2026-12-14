import type { DiffChange } from "./api";

interface ScopeRow {
  operation: string;
  path?: string;
}

// OpenAPI may report several response paths on one operation. gRPC and
// GraphQL report operations using the shared type without per-use paths.
export function diffScope(change: DiffChange) {
  const operations = new Map<string, Set<string>>();
  const include = (operation: string) => {
    if (!operations.has(operation)) operations.set(operation, new Set());
  };
  for (const operation of change.affected_operations ?? []) include(operation);
  for (const { operation, path } of change.locations ?? []) {
    include(operation);
    operations.get(operation)!.add(path);
  }

  const rows: ScopeRow[] = [];
  let locations = 0;
  for (const [operation, paths] of operations) {
    if (!paths.size) rows.push({ operation });
    for (const path of paths) rows.push({ operation, path });
    locations += paths.size;
  }
  return { rows, operations: operations.size, locations };
}

export function scopePage(rows: ScopeRow[], query: string, page: number, pageSize = 25) {
  const term = query.trim().toLowerCase();
  const matches = term
    ? rows.filter((row) => row.operation.toLowerCase().includes(term) || row.path?.toLowerCase().includes(term))
    : rows;
  const total = matches.length;
  const last = Math.max(0, Math.ceil(total / pageSize) - 1);
  const current = Math.min(page, last);
  const start = current * pageSize;
  return { rows: matches.slice(start, start + pageSize), total, start, current, last };
}
