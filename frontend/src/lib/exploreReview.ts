import type { ServiceGraph, GoJSONCall, DiscoveredService, GraphNode, DiffChange, ExploreReview, ExploreReviewCaller, ExploreReviewFile, ExploreReviewRoute, ExploreSession, GoJSONGroup, GoJSONScan } from "./api";

export function reviewBase(session: ExploreSession) {
  return session.source === "repository" ? session.review_base?.trim() || undefined : undefined;
}

export function reviewSubtitle(project: string, base: string, head?: string) {
  return head ? `${project} · Pinned commits · Base ${base.slice(0, 12)} → Head ${head.slice(0, 12)}`
    : `${project} · Working tree vs ${base}. Stage new files to include them.`;
}

// A new Explore session can reuse the same port. Never attach a different
// commit range (or a working tree response) to an already displayed snapshot.
export function reviewMatchesSession(report: ExploreReview, base: string, head?: string) {
  return head ? report.head_commit === head && report.base_commit === base : !report.head_commit;
}

const priority = { invalid: 0, breaking: 1, warning: 2, other: 3 };

function classify(file: ExploreReviewFile) {
  if (file.error || !file.diff) return "invalid";
  if (file.diff.is_breaking || file.diff.breaking_count > 0) return "breaking";
  return file.diff.warning_count ? "warning" : "other";
}

export interface ReviewRow {
  file: ExploreReviewFile;
  kind: keyof typeof priority;
}

export function reviewSummary(report: ExploreReview) {
  const scan = report.caller_scan;
  const callerError = scan?.error || (scan?.commit && scan.commit !== report.base_commit
    ? "The caller scan used another commit. Check again to refresh the evidence."
    : undefined);
  // Breaking counts are changes, invalid counts are files. Absence of
  // caller evidence never changes a compatibility result.
  const rows = (report.files ?? []).map<ReviewRow>((file) => ({
    file: callerError ? { ...file, callers: undefined } : file, kind: classify(file),
  }))
    .sort((a, b) => priority[a.kind] - priority[b.kind]);
  const invalid = Math.max(report.invalid_count ?? 0, rows.filter((row) => row.kind === "invalid").length);
  const breaking = Math.max(report.breaking_count ?? 0,
    rows.reduce((sum, row) => sum + (row.kind === "breaking" ? row.file.diff?.breaking_count || 1 : 0), 0));
  const shared = report.shared_component_gaps?.length ?? 0;
  const headline = [
    breaking && `${breaking} breaking ${breaking === 1 ? "change" : "changes"}`,
    invalid && `${invalid} invalid ${invalid === 1 ? "file" : "files"}`,
    shared && "Shared OpenAPI comparison incomplete",
  ].filter(Boolean).join(" · ");
  const wire = report.wire_scan && wireSummary(report.wire_scan);
  return {
    rows, callerError, breaking, invalid, wire,
    headline: headline || wire?.advisory || (rows.length ? "No breaking changes detected" : "No tracked contract changes"),
  };
}

// A group can cover many Go types. Keep these field counts out of the
// explicit contract verdict, even if a reference looks like a consumer.
export function wireSummary(scan: GoJSONScan) {
  const fields = scan.groups.reduce((sum, group) => sum + group.changes.length, 0);
  const incomplete = !!scan.error || scan.issues.length > 0;
  const advisory = fields ? `Advisory · ${fields} Go JSON ${fields === 1 ? "field" : "fields"} to review`
    : incomplete ? "Go JSON check incomplete" : undefined;
  return { scan, fields, incomplete, advisory };
}

export function filterWireIssues(issues: GoJSONScan["issues"], query: string) {
  const term = query.trim().toLowerCase();
  const matches = (value?: string) => value?.toLowerCase().includes(term);
  return term ? issues.filter(({ location, message, codecs, removed_tags }) =>
    matches(location) || matches(message) ||
    removed_tags?.some(tag => matches(tag.key) || matches(tag.symbol) || matches(tag.base) ||
      matches(tag.embedded?.embedding) || matches(tag.embedded?.symbol) || matches(tag.embedded?.declaration)) ||
    codecs?.some(c => matches(c.method) || matches(c.base) || matches(c.target))) : issues;
}

export function wireGuidance(group: GoJSONGroup) {
  if (group.candidate) {
    return {
      label: "Possible rename",
      advice: "One key disappeared as another appeared. Confirm they represent the same value before accepting both names.",
    };
  }
  switch (group.kind) {
    case "strict_addition": return {
      label: "New key, strict reader",
      advice: "A baseline decoder rejects unknown fields. Send it a full message with the new key present, then update readers before writers.",
    };
    case "renamed": return {
      label: "Key renamed",
      advice: "Readers expecting the old key may miss the value. Teach readers both names before switching writers.",
    };
    case "removed": return {
      label: "Key removed",
      advice: "Older readers may still need this key. Make it optional for readers before removing it from new messages.",
    };
    case "ignored": return {
      label: "Field ignored",
      advice: "Go’s default JSON encoder and decoder skip this field. Check for lost values when reading and rewriting older messages.",
    };
    case "shape_changed": return {
      label: "Shape changed",
      advice: group.changes?.[0]?.after_shape?.startsWith("array[")
        ? "A shorter fixed array silently drops trailing elements. Check the decoded length as well as the error."
        : "A reader may reject the new value or interpret it differently. Support both shapes before switching writers.",
    };
  }
}

// Keep each matching group intact. Put the matching field and base reference
// on the first page so a deep hit is visible even in a large package.
export function filterWireGroups(groups: GoJSONGroup[], query: string) {
  const term = query.trim().toLowerCase();
  if (!term) return groups;
  const matches = (value?: string) => value?.toLowerCase().includes(term);
  return groups.flatMap((group) => {
    const hits: GoJSONGroup["changes"] = [];
    const rest: GoJSONGroup["changes"] = [];
    for (const change of group.changes) {
      const uses = prioritizeMatches(change.uses, (use) =>
        [use.kind, use.location, use.symbol, use.helper, use.request, use.strict_at].some(matches));
      const calls = prioritizeMatches(change.calls, (call) =>
        [call.operation, call.consumer, call.producer, call.registration, call.call, call.decode].some(matches));
      if (uses || calls) hits.push({ ...change, calls: calls ?? change.calls, uses: uses ?? change.uses });
      else if ([`${change.package}.${change.type}.${change.field}`, change.location, change.previous_location,
        change.before_shape, change.after_shape].some(matches)) hits.push(change);
      else rest.push(change);
    }
    if (hits.length) return [{ ...group, changes: hits.concat(rest) }];
    return [group.before, group.after, wireGuidance(group).label].some(matches) ? [group] : [];
  });
}

// Keep the optional source check independent of the contract verdict. Treat
// incomplete or stale results as unavailable even if the list looks empty.
export function routeResult(report: ExploreReview) {
  const scan = report.route_scan;
  if (scan?.error) return { error: scan.error };
  if (!scan || !Array.isArray(scan.removed)) return { error: "The review did not include route results." };
  if (!scan.commit || scan.commit !== report.base_commit) return { error: "The route scan used a different Git base." };
  for (const row of scan.removed) {
    const move = row?.possible_move;
    if (move === undefined) continue;
    const from = move?.base_handler, to = move?.target_handler;
    if (!move?.route || !move.registration || !from?.file || !from?.name || !to || to.file !== from.file ||
      to.name !== from.name || ![from.start, to.start].every(line => Number.isSafeInteger(line) && line > 0)) {
      return { error: "The review returned incomplete evidence for a possible route move." };
    }
  }
  if (scan.go_error_branches !== undefined && (!Array.isArray(scan.go_error_branches) ||
    scan.go_error_branches.some(item => {
      if (!item || [item.service_name, item.route, item.file].some(value => typeof value !== "string" || !value.trim())) return true;
      if (!item.before && !item.after) return true;
      if (item.before && item.after && (item.before.error_symbol !== item.after.error_symbol ||
        item.before.status_argument === item.after.status_argument)) return true;
      return [item.before, item.after].some(b => b !== undefined && (!b ||
        [b.error_symbol, b.writer].some(value => typeof value !== "string" || !value.trim()) ||
        !Number.isSafeInteger(b.line) || b.line < 1 || !Number.isSafeInteger(b.status_line) || b.status_line < b.line ||
        !Number.isSafeInteger(b.status_argument) || b.status_argument < 400 || b.status_argument > 599));
    }))) {
    return { error: "The review returned incomplete evidence for a Go error branch." };
  }
  if (scan.new_route_calls !== undefined && (!Array.isArray(scan.new_route_calls) ||
    scan.new_route_calls.some(c => !c || [c.producer, c.consumer, c.call, c.operation, c.registration]
      .some(value => typeof value !== "string" || !value.trim())))) {
    return { error: "The review returned incomplete evidence for a new route call." };
  }
  if (scan.response_maps !== undefined && (!Array.isArray(scan.response_maps) ||
    scan.response_maps.some((item) => {
      if (!item?.route || (item.removed !== undefined && !Array.isArray(item.removed)) ||
        (item.new_reads !== undefined && !Array.isArray(item.new_reads)) ||
        (item.changed_types !== undefined && !Array.isArray(item.changed_types)) ||
        (item.made_optional !== undefined && !Array.isArray(item.made_optional))) return true;
      if (item.removed?.some(key => !key?.field) ||
        item.changed_types?.some(key => !key?.field || !key.location || !key.target ||
          typeof key.json_type !== "string" || typeof key.target_type !== "string" ||
          !key.json_type || !key.target_type || key.json_type === key.target_type) ||
        item.made_optional?.some(key => !key?.field || !key.location || !key.target)) return true;
      if (item.new_reads?.some(read => !read?.consumer || !read.call || !read.key?.field || !read.key.location ||
        !read.key.encode || !read.possible_read?.location || !read.possible_read.body || read.key.field !== read.possible_read.field)) return true;
      return !item.unresolved && !item.removed?.length && !item.changed_types?.length && !item.made_optional?.length && !item.new_reads?.length;
    }))) {
    return { error: "The review returned invalid response key evidence." };
  }
  return { scan };
}

// Bring matching source locations onto the first page without hiding other callers.
function prioritizeMatches<T>(rows: T[] | undefined, matches: (row: T) => boolean | undefined) {
  if (!rows?.length) return;
  const hits: T[] = [];
  const rest: T[] = [];
  for (const row of rows) (matches(row) ? hits : rest).push(row);
  return hits.length ? hits.concat(rest) : undefined;
}

function prioritizeCallers(callers: ExploreReviewCaller[] | undefined, matches: (value?: string) => boolean | undefined) {
  return prioritizeMatches(callers, (c) => matches(c.consumer) || matches(c.producer) || matches(c.evidence) || matches(c.operation_key));
}

export function filterReviewRoutes(routes: ExploreReviewRoute[], query: string) {
  const term = query.trim().toLowerCase();
  if (!term) return routes;
  const matches = (text?: string) => text?.toLowerCase().includes(term);
  return routes.flatMap((route) => {
    const callers = prioritizeCallers(route.callers, matches);
    const probeMatch = (p: NonNullable<ExploreReviewRoute["probes"]>[number]) =>
      [p.kind, p.location, p.workload, p.namespace, p.chart].some(matches);
    if (route.probes?.some(probeMatch)) {
      const probes = [...route.probes].sort((a, b) => Number(probeMatch(b)) - Number(probeMatch(a)));
      return [{ ...route, probes, callers: callers ?? route.callers }];
    }
    if (callers) return [{ ...route, callers }];
    const move = route.possible_move;
    return [route.service_name, route.route, route.location, route.operation, route.spec_path,
      move?.route, move?.registration, move?.target_handler?.file, move?.target_handler?.name,
      ...(route.test_references ?? [])].some(matches) ? [route] : [];
  });
}

export function filterReviewFiles(rows: ReviewRow[], query: string) {
  const term = query.trim().toLowerCase();
  if (!term) return rows;
  const matches = (text?: string) => text?.toLowerCase().includes(term);
  return rows.flatMap(({ file, kind }) => {
    const callers = prioritizeCallers(file.callers, matches);
    if (callers) return [{ file: { ...file, callers }, kind }];
    return matches(file.path) || matches(kind) || matches(file.error) || matches(file.diff?.protocol)
      ? [{ file, kind }] : [];
  });
}

export function filesWithBreakingRule(rows: ReviewRow[], rule: string) {
  if (!rule) return rows;
  return rows.filter(row => row.file.diff?.changes?.some(c => c.severity === "breaking" && c.code === rule));
}

export function filterReviewChanges(rows: DiffChange[], query: string) {
  const term = query.trim().toLowerCase();
  if (!term) return rows;
  return rows.filter(c => [c.code, c.message, c.path, c.field_path, c.operation, c.direction, c.severity, ...(c.affected_operations ?? [])]
    .some(value => value?.toLowerCase().includes(term)));
}

const severity = { breaking: 0, warning: 1, info: 2 };

export function reviewChanges(changes: DiffChange[]) {
  return [...changes].sort((a, b) => severity[a.severity] - severity[b.severity]);
}

// Relate a base source location to the nearest known project root on this
// map. Directory membership alone cannot establish a deployment or a call.
export function projectRoots(services: DiscoveredService[], nodes: GraphNode[]) {
  const byName = new Map<string, GraphNode | undefined>();
  for (const node of nodes) byName.set(node.name, byName.has(node.name) ? undefined : node);
  const roots = new Map<string, GraphNode | undefined>();
  for (const service of services) {
    const root = service.root_path;
    if (!root || root === "." || service.source === "kubernetes") continue;
    const node = byName.get(service.name);
    roots.set(root, roots.has(root) || service.source !== "code-marker" ? undefined : node);
  }
  return roots;
}

export function relatedProjects(group: GoJSONGroup, roots: ReturnType<typeof projectRoots>) {
  const found = new Set<GraphNode>();
  for (const change of group.changes) {
    for (const ref of change.uses ?? []) {
      let dir = ref.location;
      while (dir.includes("/")) {
        dir = dir.slice(0, dir.lastIndexOf("/"));
        if (!roots.has(dir)) continue;
        const node = roots.get(dir);
        if (node) found.add(node);
        break;
      }
    }
  }
  return [...found].sort((a, b) => a.name.localeCompare(b.name));
}

// A base call may have vanished or changed providers in the displayed map.
// Link only when the map independently matches this exact static operation.
export function mappedCall(call: GoJSONCall, graph?: ServiceGraph) {
  if (!graph || !call.consumer || !call.call) return;
  const candidates = graph.edges.filter((edge) =>
    edge.consumer_name === call.consumer && edge.producer_name === call.producer &&
    edge.operations?.some((op) => op.source === "static" && op.operation_key === call.operation));
  if (candidates.length !== 1) return;
  return `/services/${encodeURIComponent(candidates[0].consumer_id)}?tab=dependencies&operation=${encodeURIComponent(call.operation)}`;
}

// A normal review can pass on a finding that a freeze must block.
// Verify the effective policy, scope and full SHA before offering a CI command.
export function freezeMatchesSession(report: ExploreReview, base: string, head?: string, pinned?: string) {
  const brief = report.brief;
  const sha = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/;
  return !!brief?.freeze && (brief.gate === "pass" || brief.gate === "fail") &&
    sha.test(report.base_commit) && (!head || sha.test(head)) &&
    reviewMatchesSession(report, base, head) && (!pinned || report.base_commit === pinned) &&
    brief.base_commit === report.base_commit && brief.head_commit === report.head_commit &&
    report.route_scan?.commit === report.base_commit &&
    (brief.gate === "fail" || (!report.route_scan.error && ["compared", "no_edits"].includes(brief.coverage.route_check)));
}

export function freezeHeading(report: ExploreReview) {
  if (report.brief?.gate === "fail") return "Freeze would block this change";
  if (report.brief?.status === "needs_review") return "Freeze passes · Review the evidence";
  if (report.brief?.coverage.route_check === "no_edits") return "No tracked edits against the baseline";
  return "Freeze passes within the checks below";
}

export function routeAdvisory(scan?: ExploreReview["route_scan"]) {
  if (!scan) return;
  const routes = scan.removed.length;
  const calls = scan.new_route_calls?.length ?? 0;
  const branches = scan.go_error_branches?.length ?? 0;
  const keys = scan.response_maps?.reduce((sum, row) => sum + (row.removed?.length ?? 0), 0) ?? 0;
  const types = scan.response_maps?.reduce((sum, row) => sum + (row.changed_types?.length ?? 0), 0) ?? 0;
  const optional = scan.response_maps?.reduce((sum, row) => sum + (row.made_optional?.length ?? 0), 0) ?? 0;
  const reads = scan.response_maps?.reduce((sum, row) => sum + (row.new_reads?.length ?? 0), 0) ?? 0;
  const gaps = scan.response_maps?.filter((row) => row.unresolved).length ?? 0;
  const labels = [
    branches && `${branches} error branch ${branches === 1 ? "change" : "changes"}`,
    scan.go_error_branches_skipped && "Partial error branch coverage",
    routes && `${routes} possible route ${routes === 1 ? "removal" : "removals"}`,
    calls && `${calls} ${calls === 1 ? "call to a new route" : "calls to new routes"}`,
    keys && `${keys} removed response ${keys === 1 ? "key" : "keys"}`,
    types && `${types} response type ${types === 1 ? "change" : "changes"}`,
    optional && `${optional} newly optional ${optional === 1 ? "key" : "keys"}`,
    reads && `${reads} new client ${reads === 1 ? "read" : "reads"}`,
    gaps && `${gaps} unresolved ${gaps === 1 ? "response" : "responses"}`,
  ].filter(Boolean);
  if (labels.length) return `Advisory · ${labels.join(" · ")}`;
}
