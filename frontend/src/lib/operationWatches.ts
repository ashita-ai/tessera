import type { DiscoverScanResult, DiscoveredSpecInfo, RouteMatch } from "./api";
import type { InventoryRoute } from "./contractInventory";

export interface WatchTarget {
  service: string;
  operation: string;
  spec_path?: string;
  registration_file?: string;
}

export interface OperationWatch extends WatchTarget {
  mode: "any" | "breaking" | "source";
  destination: string;
}

export interface WatchFile {
  version: 1;
  watches: OperationWatch[];
}

export interface WatchPreview {
  base_commit: string;
  head_commit?: string;
  results: {
    watch: OperationWatch;
    status: "changed" | "unchanged" | "incomplete";
    reasons: string[];
    callers: string[];
  }[];
  notifications: { destination: string; text: string }[];
}

export const watchFileName = "tessera-watches.json";
export const watchSizeLimit = 512 * 1024;
export const watchModes = { any: "Any API change", breaking: "Breaking changes", source: "Any change + file edits" };

export function watchModeHelp(mode: OperationWatch["mode"], target: WatchTarget) {
  if (mode === "source") return "Includes Any API change plus every edit to the registration file, even unrelated edits. Separate handler files are outside this file check.";
  if (mode === "breaking") {
    if (!target.spec_path) return "Only flag a missing route registration.";
    return target.registration_file ? "Only specification breaks and removed routes." : "Only breaking changes to the specification.";
  }
  const details = [];
  if (target.spec_path) details.push("Compatible and breaking changes detected in the specification.");
  if (target.registration_file) {
    details.push("Added or missing registrations.");
    if (!target.spec_path) details.push("Edits to a caller line alongside an edit to the route file.");
  }
  if (target.operation.includes(" /")) details.push("Linked Go JSON changes. Handler behavior can still change undetected.");
  return details.join(" ");
}

export function watchTarget(route: Pick<InventoryRoute, "provider" | "operation" | "location" | "coverage" | "spec">): WatchTarget {
  const target: WatchTarget = { service: route.provider, operation: route.operation };
  if (route.coverage === "matched" && route.spec && !route.spec.startsWith("inferred:")) target.spec_path = route.spec;
  if (route.location) target.registration_file = route.location.replace(/:[1-9]\d*$/, "");
  return target;
}

// The service page shows the current contracts, which may include local edits
// since startup. Bind only operations imported from an unambiguous scan file.
export function serviceWatchTargets(scan: DiscoverScanResult, provider: string) {
  const specs = new Map<string, DiscoveredSpecInfo | undefined>();
  for (const spec of scan.specs ?? []) {
    if (spec.service_name !== provider || !spec.interface_id) continue;
    specs.set(spec.interface_id, specs.has(spec.interface_id) ? undefined : spec);
  }
  const matches = new Map<string, RouteMatch | undefined>();
  for (const match of scan.route_matches ?? []) {
    if (match.service_name !== provider) continue;
    const key = JSON.stringify([match.spec_path, match.operation]);
    matches.set(key, matches.has(key) ? undefined : match);
  }
  const sources = (scan.services ?? []).filter(service => service.name === provider);
  const registrations = sources.length === 1 ? sources[0].runtime_needs?.route_locations : undefined;
  const targets = new Map<string, Map<string, WatchTarget>>();
  for (const [id, spec] of specs) {
    if (!spec) continue;
    const operations = new Map<string, WatchTarget>();
    const inferred = spec.rel_path.startsWith("inferred:");
    for (const operation of spec.operation_keys ?? []) {
      const key = JSON.stringify([spec.rel_path, operation]);
      const match = matches.get(key);
      if (!match && matches.has(key)) continue;
      const target = match || inferred
        ? watchTarget({
          provider, operation, spec: spec.rel_path, coverage: inferred ? "unverified" : "matched",
          location: inferred ? registrations?.[operation] : match?.location,
        })
        : { service: provider, operation, spec_path: spec.rel_path };
      if (validTarget(target)) operations.set(operation, target);
    }
    if (operations.size) targets.set(id, operations);
  }
  return targets;
}

export function slackVariable(destination: string) {
  return "TESSERA_SLACK_" + destination.toUpperCase().replaceAll("-", "_");
}

export function validDestination(value: string) {
  return /^[a-z][a-z0-9-]{0,31}$/.test(value);
}

const utf8 = new TextEncoder();

function validText(text: string, bytes: number) {
  return typeof text === "string" && text.length > 0 && text.trim() === text && !/\p{Cc}|\\|:\/\//u.test(text)
    && utf8.encode(text).length <= bytes;
}

function validFile(file: string) {
  return validText(file, 1024) && !/[:?#]/.test(file) &&
    file.split("/").every(part => part !== "" && part !== "." && part !== "..");
}

export function validTarget(target: WatchTarget) {
  return validText(target.service, 200) && validText(target.operation, 500) && !/[*?#]/.test(target.operation)
    && !!(target.registration_file || target.spec_path)
    && (target.registration_file === undefined || validFile(target.registration_file))
    && (target.spec_path === undefined || validFile(target.spec_path));
}

export function sameOperation(a: WatchTarget, b: WatchTarget) {
  return a.service === b.service && a.operation === b.operation && a.spec_path === b.spec_path;
}

function ruleMatches(a: OperationWatch, b: OperationWatch) {
  return sameOperation(a, b) && a.destination === b.destination;
}

const keys = new Set(["service", "operation", "spec_path", "registration_file", "mode", "destination"]);

function validWatch(w: OperationWatch) {
  return w && typeof w === "object" && Object.keys(w).every(key => keys.has(key)) && validTarget(w)
    && typeof w.destination === "string" && validDestination(w.destination)
    && typeof w.mode === "string" && Object.hasOwn(watchModes, w.mode) && (w.mode !== "source" || !!w.registration_file);
}

export function saveWatch(watches: OperationWatch[], watch: OperationWatch, editing?: OperationWatch) {
  if (!validWatch(watch)) throw new Error("Use a valid destination and repository-relative files for this watch.");
  if (watches.some(w => w !== editing && ruleMatches(w, watch))) {
    throw new Error("This destination already watches this operation. Edit the existing watch to change its mode.");
  }
  if (!editing && watches.length >= 100) throw new Error("The watch file can contain up to 100 watches.");
  const next = editing ? watches.map(w => w === editing ? watch : w) : [...watches, watch];
  if (utf8.encode(watchJSON(next)).length > watchSizeLimit) throw new Error("The combined watch file would exceed 512 KiB.");
  return next;
}

export function watchJSON(watches: OperationWatch[]) {
  return JSON.stringify({ version: 1, watches } satisfies WatchFile, null, 2) + "\n";
}

// Merge atomically. Imported settings must never overwrite an existing rule
// or add arbitrary properties to the next preview request.
export function importWatches(text: string, current: OperationWatch[]) {
  if (utf8.encode(text).length > watchSizeLimit) throw new Error("Choose a JSON file up to 512 KiB.");
  let data: WatchFile;
  try {
    data = JSON.parse(text);
  } catch {
    throw new Error("Choose a valid tessera-watches.json file.");
  }
  if (data?.version !== 1 || !Array.isArray(data.watches) || !data.watches.length || data.watches.length > 100 ||
      Object.keys(data).some(key => key !== "version" && key !== "watches")) {
    throw new Error("Use a version 1 file with 1 to 100 watches and no extra settings.");
  }
  let next = current;
  for (const [i, watch] of data.watches.entries()) {
    // The CLI accepts both an omitted optional path and the empty string.
    if (watch?.spec_path === "") delete watch.spec_path;
    if (watch?.registration_file === "") delete watch.registration_file;
    if (!validWatch(watch)) throw new Error(`Check watch ${i + 1}. Use relative files, a mode and a destination name. Remove URLs and extra settings.`);
    const match = next.find(w => ruleMatches(w, watch));
    if (match && match.mode === watch.mode && match.registration_file === watch.registration_file) continue;
    next = saveWatch(next, watch);
  }
  return next;
}

// A working-tree comparison resolves its base ref at preview time. A pinned
// comparison must return both exact commits and the requested rule set.
export function matchesWatchPreview(data: WatchPreview, watches: OperationWatch[], base: string, head?: string) {
  if (!data.base_commit || (head ? data.head_commit !== head || data.base_commit !== base : !!data.head_commit)) return false;
  return data.results?.length === watches.length && data.results.every(({ watch, status }, i) => {
    const requested = watches[i];
    return watch && ruleMatches(watch, requested) && watch.mode === requested.mode &&
      watch.registration_file === requested.registration_file && ["changed", "unchanged", "incomplete"].includes(status);
  });
}
