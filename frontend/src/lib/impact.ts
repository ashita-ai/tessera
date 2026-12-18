import type { ApiRow } from "./apiMap";
import type { WatchTarget } from "./operationWatches";

export interface ImpactQuery {
  file: string;
  line?: number;
  offset?: number;
}

interface Declaration {
  path_line: number;
  method_line?: number;
  responses?: string[];
}
export interface ResponseRead {
  client_call?: string; field: string; body: string; location: string;
  method?: string; optional_method?: boolean; fallback?: string; destructured?: boolean;
}

export interface PathCheck {
  path: string;
  line: number;
  function: string;
  via?: number[];
  possible_requests?: { request: string; invocation?: string }[];
  omitted_requests?: number;
}

export interface GoResponseKey {
  json_type?: string;
  field: string;
  location: string;
  encode: string;
  writer?: string;
  declared?: boolean;
  optional?: boolean;
}

interface ContractSite {
  path: string;
  valid: boolean;
  definition?: { start: number; end: number };
  declarations?: Declaration[];
  reference_lines?: number[];
  sibling_lines?: number[];
  document_issue?: { kind: "duplicate_key" | "sibling_component" | "unresolved_schema"; lines: number[]; omitted?: number };
}

export function referenceTrail(spec: ContractSite, input: ImpactQuery) {
  return [
    ...(spec.reference_lines ?? []).map(line => spec.path + ":" + line),
    ...(spec.sibling_lines ?? []).map(line => input.file + ":" + line),
  ];
}

export interface ImpactHit {
  service: string;
  operation: string;
  matched_by: string[];
  contract_state: "matched" | "conflict" | "invalid" | "ambiguous" | "source_only" | "spec_only" | "unknown";
  registrations?: {
    location: string;
    handler?: { name: string; file: string; start: number; end: number };
    path_checks?: PathCheck[];
    omitted_checks?: number;
  }[];
  contracts?: ContractSite[];
  call_sites: {
    consumer: string;
    location: string;
    client_calls?: string[];
    omitted_client_calls?: number;
    possible_read?: ResponseRead;
    additional_reads?: ResponseRead[];
    omitted_reads?: number;
  }[];
  response_keys?: GoResponseKey[];
  omitted_response_keys?: number;
  omitted_sites?: number;
  watch_arguments?: WatchTarget;
  handler_write?: { line: number; key: string; named_in_success_response: boolean; allows_additional_properties: boolean };
}
export interface ImpactReport {
  dynamic_path?: {
    consumer: string;
    call: string;
    service: string;
    segment: number;
    candidates: { route: string; registration: string }[];
  };
  scope: "commit" | "working_tree" | "workspace";
  commit?: string;
  query_tracked?: boolean;
  status: "located" | "conflict" | "incomplete" | "unresolved";
  total_matches: number;
  next_offset?: number;
  results: ImpactHit[];
  unknowns: string[];
  next_action: string;
}

// Explicit traces must reread the current tree even when remounting the
// same query before the query cache has had a chance to discard it.
export const traceOptions = {
  gcTime: 0, staleTime: 0, retry: false, refetchOnMount: "always" as const,
  refetchOnWindowFocus: false, refetchOnReconnect: false,
};

export function tracePage(report: ImpactReport, offset: number) {
  // The working tree can change between requests. An empty later page
  // carries neither usable coordinates nor evidence for a handoff.
  if (offset && !report.results.length) return;
  return {
    previous: Math.max(0, offset - 5),
    next: report.next_offset,
    start: report.results.length ? offset + 1 : 0,
    end: offset + report.results.length,
  };
}

export function traceSearch(params: URLSearchParams, file: string) {
  const next = new URLSearchParams(params);
  next.set("view", "api");
  next.set("trace", file);
  return "?" + next;
}

// Start from a real call when possible. A spec-only workspace can still
// demonstrate tracing by file even without a registered handler.
export function traceExample(rows: ApiRow[]) {
  for (const row of rows) {
    const caller = row.callers.find(c => parseLocation(c.location));
    if (caller) return caller.location;
  }
  return rows.find(row => row.location && parseLocation(row.location))?.location
    ?? rows.find(row => row.target.spec_path && parseLocation(row.target.spec_path))?.target.spec_path;
}

export function parseLocation(value: string): ImpactQuery | undefined {
  const text = value.trim();
  const [file, raw, ...extra] = text.split(":");
  if (!file || file !== file.trim() || extra.length || /[?#=@\\\p{Cc}]/u.test(file.replaceAll("/@", "/")) || new TextEncoder().encode(file).length > 256 ||
    file.split("/").some(s => ["", ".", "..", ".git"].includes(s))) return;
  if (raw === undefined) return { file };
  if (!/^[1-9]\d*$/.test(raw) || Number(raw) > 2147483647) return;
  return { file, line: Number(raw) };
}

// Keep the path on the request. Use a shorter label only when both
// coordinates unambiguously point to the same source file.
export function lineLabel(request: string, location: string) {
  const line = parseLocation(location);
  return line?.line && parseLocation(request)?.file === line.file ? `Line ${line.line}` : location;
}

// Compare literal status keys, never infer runtime behavior from the spec.
export function responseDifferences(sites: Declaration[]) {
  const codes = new Set(sites.flatMap(s => s.responses ?? []));
  return [...codes].filter(code => sites.some(s => !s.responses?.includes(code))).sort();
}

export function impactHandoff(input: ImpactQuery, report: ImpactReport) {
  return JSON.stringify({ request: { name: "tessera_impact", arguments: input }, result: report }, null, 2);
}
