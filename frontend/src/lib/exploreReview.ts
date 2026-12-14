import type { DiffChange, ExploreReview, ExploreReviewCaller, ExploreReviewFile, ExploreReviewRoute, ExploreSession } from "./api";

export function reviewBase(session: ExploreSession) {
  return session.source === "repository" ? session.review_base?.trim() || undefined : undefined;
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
  const headline = [
    breaking && `${breaking} breaking ${breaking === 1 ? "change" : "changes"}`,
    invalid && `${invalid} invalid ${invalid === 1 ? "file" : "files"}`,
  ].filter(Boolean).join(" · ");
  return {
    rows, callerError, breaking, invalid,
    headline: headline || (rows.length ? "No breaking changes detected" : "No tracked contract changes"),
  };
}

// Keep the optional source check independent of the contract verdict. Treat
// incomplete or stale results as unavailable even if the list looks empty.
export function routeResult(report: ExploreReview) {
  const scan = report.route_scan;
  if (scan?.error) return { error: scan.error };
  if (!scan || !Array.isArray(scan.removed)) return { error: "The review did not include route results." };
  if (!scan.commit || scan.commit !== report.base_commit) return { error: "The route scan used a different Git base." };
  return { scan };
}

// Bring matching source locations onto the first page without hiding other callers.
function prioritizeCallers(callers: ExploreReviewCaller[] | undefined, matches: (value?: string) => boolean | undefined) {
  if (!callers?.length) return;
  const hits: ExploreReviewCaller[] = [];
  const rest: ExploreReviewCaller[] = [];
  for (const c of callers) {
    const hit = matches(c.consumer) || matches(c.producer) || matches(c.evidence) || matches(c.operation_key);
    (hit ? hits : rest).push(c);
  }
  return hits.length ? hits.concat(rest) : undefined;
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
    return [route.service_name, route.route, route.location, route.operation, route.spec_path].some(matches) ? [route] : [];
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

const severity = { breaking: 0, warning: 1, info: 2 };

export function reviewChanges(changes: DiffChange[]) {
  return [...changes].sort((a, b) => severity[a.severity] - severity[b.severity]);
}
