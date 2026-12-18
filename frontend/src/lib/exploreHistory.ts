import type { ExploreHistory, HistoryEntry } from "./api";

// History can start at a new HEAD on a working tree map. A pinned map must
// keep the exact same starting point. Only full Git object IDs are selectable.
export function historyMatchesSession(history: ExploreHistory, pinnedHead?: string) {
  const fullID = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/i;
  return fullID.test(history.head_commit) && (!pinnedHead || pinnedHead === history.head_commit) &&
    Array.isArray(history.entries) &&
    history.entries.every((entry) => fullID.test(entry.base_commit) && fullID.test(entry.head_commit));
}

export function historyMapContext(entry: HistoryEntry, pinnedHead?: string) {
  const matchesMap = entry.head_commit === pinnedHead;
  const map = pinnedHead ? `commit ${pinnedHead.slice(0, 12)}` : "the original working tree scan";
  return {
    matchesMap,
    note: matchesMap ? "This commit matches the map." : `Historical comparison. The map still shows ${map}.`,
  };
}

function count(n: number, label: string) {
  return `${n} ${label}${n === 1 ? "" : "s"}`;
}

export function historyCounts(history: ExploreHistory) {
  const { compared_count, incomplete_count, entries } = history;
  return [
    `${count(compared_count, "commit")} compared`,
    `${entries.length} shown`,
    incomplete_count && `${incomplete_count} incomplete`,
  ].filter(Boolean).join(" · ");
}

// Go JSON counts describe groups of changes, separate from the counted
// fields in the full review and from the compatibility verdict.
export function hasResponseOrRouteRisk(entry: HistoryEntry) {
  return !!(entry.missing_registrations || entry.removed_response_keys || entry.changed_response_types ||
    entry.response_keys_made_optional || entry.response_maps_unresolved);
}

export function historyFindings(row: HistoryEntry) {
  return [
    row.breaking_count && count(row.breaking_count, "breaking change"),
    row.warning_count && count(row.warning_count, "warning"),
    row.partial_hint_count && count(row.partial_hint_count, "provisional hint"),
    row.invalid_count && count(row.invalid_count, "invalid file"),
    row.shared_component_gaps && count(row.shared_component_gaps, "shared component gap"),
    row.contract_count && count(row.contract_count, "contract file"),
    row.go_error_branch_changes && count(row.go_error_branch_changes, "error branch change"),
    row.missing_registrations && count(row.missing_registrations, "missing registration"),
    row.removed_response_keys && count(row.removed_response_keys, "removed response key"),
    row.changed_response_types && count(row.changed_response_types, "response type change"),
    row.response_keys_made_optional && count(row.response_keys_made_optional, "newly optional key"),
    row.new_route_calls && `${count(row.new_route_calls, "call")} to new routes`,
    row.new_response_reads && count(row.new_response_reads, "new client read"),
    row.response_maps_unresolved && count(row.response_maps_unresolved, "unresolved response"),
    row.wire_count && count(row.wire_count, "Go JSON group"),
    row.wire_issue_count && count(row.wire_issue_count, "Go scan issue"),
    row.error && "Review incomplete",
  ].filter(Boolean).join(" · ");
}

export function historyExample(row: HistoryEntry) {
  const example = row.example;
  if (!example) return "";
  if (example.rule === "REGISTRATION_MISSING" && example.operation) return example.operation;
  return [example.rule.toLowerCase().replaceAll("_", " "), example.operation, example.field_path]
    .filter(Boolean).join(" · ");
}

export function filterHistory(rows: HistoryEntry[], query: string) {
  const term = query.toLowerCase().trim();
  if (!term) return rows;
  return rows.filter((row) =>
    [row.head_commit, row.base_commit, row.committed_at, row.summary, row.error, historyFindings(row),
      row.example?.rule, historyExample(row)]
      .some((text) => text?.toLowerCase().includes(term)));
}
