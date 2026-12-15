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
export interface ImpactHit {
  service: string;
  operation: string;
  matched_by: string[];
  contract_state: "matched" | "conflict" | "invalid" | "ambiguous" | "source_only" | "spec_only" | "unknown";
  registrations?: { location: string; handler?: { name: string; file: string; start: number; end: number } }[];
  contracts?: { path: string; valid: boolean; definition?: { start: number; end: number }; declarations?: Declaration[] }[];
  call_sites: { consumer: string; location: string }[];
  omitted_sites?: number;
  watch_arguments?: WatchTarget;
  handler_write?: { line: number; key: string; named_in_success_response: boolean; allows_additional_properties: boolean };
}
export interface ImpactReport {
  scope: "commit" | "working_tree";
  commit?: string;
  status: "located" | "conflict" | "incomplete" | "unresolved";
  total_matches: number;
  next_offset?: number;
  results: ImpactHit[];
  unknowns: string[];
  next_action: string;
}

export function parseLocation(value: string): ImpactQuery | undefined {
  const text = value.trim();
  const [file, raw, ...extra] = text.split(":");
  if (!file || extra.length || /[?#=@\\\p{Cc}]/u.test(file) || new TextEncoder().encode(file).length > 256 ||
    file.split("/").some(s => ["", ".", "..", ".git"].includes(s))) return;
  if (raw === undefined) return { file };
  if (!/^[1-9]\d*$/.test(raw) || Number(raw) > 2147483647) return;
  return { file, line: Number(raw) };
}

// Compare literal status keys, never infer runtime behavior from the spec.
export function responseDifferences(sites: Declaration[]) {
  const codes = new Set(sites.flatMap(s => s.responses ?? []));
  return [...codes].filter(code => sites.some(s => !s.responses?.includes(code))).sort();
}

export function impactHandoff(input: ImpactQuery, report: ImpactReport) {
  return JSON.stringify({ request: { name: "tessera_impact", arguments: input }, result: report }, null, 2);
}
