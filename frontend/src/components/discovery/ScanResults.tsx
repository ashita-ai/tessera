import { useMemo, useRef, useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import type {
  ClientSnapshot, DiscoveredService, DiscoverScanResult, InferredDepInfo,
} from "@/lib/api";
import {
  checkCounts, filterScanReport, findingLabel, initialSection, isSnapshotLink, scanReport, scanSummary, serviceNeeds,
  snapshotComparison, snapshotGaps, type ScanSection,
} from "@/lib/scanReport";
import { cn } from "@/lib/utils";
import { LanguageBadge, NodeKindBadge, ProtocolBadge } from "@/components/shared/Badges";
import { ScanFinding } from "./ScanFinding";

const sections: { id: ScanSection; label: string }[] = [
  { id: "contracts", label: "Server contracts" },
  { id: "snapshots", label: "Client snapshots" },
  { id: "callers", label: "Operation callers" },
  { id: "routes", label: "Matched routes" },
  { id: "links", label: "General links" },
  { id: "checks", label: "Source checks" },
  { id: "nodes", label: "Nodes" },
];

const guidance: Record<ScanSection, string> = {
  contracts: "These specifications belong to the services that provide the interfaces.",
  snapshots: "Shared keys identify operations listed in both files. A bundled spec alone cannot show which operations the client calls.",
  callers: "Each entry names an operation found in source code or a declaration. Check the file and line or manifest. Use traces to confirm traffic.",
  routes: "Source registrations matched by method and path to one OpenAPI operation. Use traces to confirm actual calls.",
  links: "These connections have no specific operation. Register known calls or connect traces to narrow the impact of a change.",
  checks: "Static checks compare source files with their contracts. Confirm behavior with a test or trace.",
  nodes: "Inspect the services and infrastructure detected in this project.",
};

function bundleTitle({ consumer, producer }: Pick<ClientSnapshot, "consumer" | "producer">) {
  return `${consumer} bundles the ${producer} specification`;
}

function Snapshot({ snapshot, query }: { snapshot: ClientSnapshot; query: string }) {
  const term = query.toLowerCase().trim();
  const comparison = snapshotComparison(snapshot);
  return (
    <>
      <h4 className="font-semibold text-t1">{bundleTitle(snapshot)}</h4>
      <p>Client <code className="text-t1">{snapshot.rel_path}</code></p>
      <p>Server <code className="text-t1">{snapshot.producer_path}</code></p>
      {comparison && <p className="font-medium text-t1">{comparison}</p>}
      {snapshotGaps(snapshot).map(({ label, ops }, index) => {
        if (!ops?.length) return null;
        const matched = term ? ops.filter((op) => op.toLowerCase().includes(term)) : [];
        return (
          <details key={label} open={index === 0 || matched.length > 0 || ops.length <= 3}>
            <summary className="cursor-pointer py-1 font-medium text-amber">
              {label} ({ops.length})
            </summary>
            <ul tabIndex={0} aria-label={label} className="max-h-36 space-y-1 overflow-y-auto pl-2 font-mono text-[11px] text-t1">
              {(matched.length ? matched : ops).map((op) => <li key={op}>{op}</li>)}
            </ul>
            {matched.length > 0 && matched.length < ops.length && <p>Showing {matched.length} matching operations.</p>}
          </details>
        );
      })}
    </>
  );
}

function Dependency({ edge }: { edge: InferredDepInfo }) {
  const bundle = isSnapshotLink(edge);
  return (
    <>
      <h4 className="font-medium text-t1">{bundle ? bundleTitle(edge) : `${edge.consumer} → ${edge.producer}`}</h4>
      {!bundle && edge.operation_key && edge.operation_key !== "*" && (
        <p className="font-mono text-accent">{edge.operation_key}</p>
      )}
      {edge.evidence && <p className="font-mono text-[11px] text-t1">{edge.evidence}</p>}
      {!!edge.used_fields?.length && <p>Fields <code>{edge.used_fields.join(", ")}</code></p>}
      <p className="text-[11px] text-t3">{edge.source}</p>
    </>
  );
}

function ScanNode({ node, imported, searching }: { node: DiscoveredService; imported: boolean; searching: boolean }) {
  const details = Object.entries(serviceNeeds(node)).filter(([, values]) => values.length);
  return (
    <>
      <h4 className="flex flex-wrap items-center gap-1.5 font-mono text-t1">
        {imported ? (
          <Link to={`/services/${encodeURIComponent(node.name)}`} className="text-accent hover:underline">
            {node.name} &rarr;
          </Link>
        ) : node.name}
        <NodeKindBadge kind={node.kind} />
        {node.language && <LanguageBadge language={node.language} />}
      </h4>
      <p className="text-[11px]">{node.source}{node.root_path && ` · ${node.root_path}`}</p>
      {details.length > 0 && (
        <details open={searching}>
          <summary className="cursor-pointer text-accent">Routes, ownership and runtime needs</summary>
          <dl className="mt-1 space-y-1">
            {details.map(([label, values]) => (
              <div key={label}>
                <dt className="font-medium text-t1">{label}</dt>
                <dd className="font-mono text-[11px]">{values.join(", ")}</dd>
              </div>
            ))}
          </dl>
        </details>
      )}
    </>
  );
}

const pageSize = 12;
function ResultsList({ label, count, item }: { label: string; count: number; item: (index: number) => ReactNode }) {
  const [page, setPage] = useState(0);
  const start = page * pageSize;
  const end = Math.min(count, start + pageSize);
  return (
    <>
      {count > pageSize && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span role="status">{start + 1}–{end} of {count}</span>
          <div className="flex gap-3">
            <button type="button" disabled={!page} className="py-1 text-accent disabled:text-t3" onClick={() => setPage(page - 1)}>Previous</button>
            <button type="button" disabled={end === count} className="py-1 text-accent disabled:text-t3" onClick={() => setPage(page + 1)}>Next</button>
          </div>
        </div>
      )}
      <ul key={page} tabIndex={0} aria-label={label} className="max-h-80 divide-y divide-line overflow-y-auto rounded-lg border border-line bg-bg-raised">
        {Array.from({ length: end - start }, (_, i) => (
          <li key={i} className="space-y-1 px-3 py-2.5">{item(start + i)}</li>
        ))}
      </ul>
    </>
  );
}

export function ScanResults({ result }: { result: DiscoverScanResult }) {
  const all = useMemo(() => scanReport(result), [result]);
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState(() => initialSection(all));
  const [checkCode, setCheckCode] = useState("");
  const [contract, setContract] = useState("");
  const results = useRef<HTMLDivElement>(null);
  const filtered = useMemo(() => filterScanReport(all, query), [all, query]);
  const active = checkCode || contract || filtered[selected].length ? selected : initialSection(filtered);
  const label = sections.find(({ id }) => id === active)!.label;
  const scoped = contract ? filtered.checks.filter((check) => check.spec_path === contract) : filtered.checks;
  const counts = checkCounts(scoped);
  const checks = checkCode ? scoped.filter((check) => check.code === checkCode) : scoped;
  const count = active === "checks" ? checks.length : filtered[active].length;
  const { byPath, invalidPaths, affected, changedSnapshots, usedGaps } = useMemo(() => scanSummary(all), [all]);
  const published = result.report?.contracts_published ?? 0;
  const imported = new Set(result.report?.services_discovered ?? []);

  const select = (section: ScanSection, code = "", path = "") => {
    setSelected(section);
    setCheckCode(code);
    setContract(path);
  };
  const jump = (section: ScanSection, code = "", path = "") => {
    setQuery("");
    select(section, code, path);
    requestAnimationFrame(() => results.current?.focus());
  };

  const item = (i: number) => {
    switch (active) {
      case "contracts": {
        const spec = filtered.contracts[i];
        const related = byPath.get(spec.rel_path) ?? 0;
        return (
          <>
            <h4 className="flex flex-wrap items-center gap-1.5 font-medium text-t1">
              {spec.service_name} / {spec.interface_name} <ProtocolBadge protocol={spec.protocol} />
            </h4>
            <p className="font-mono text-[11px]">{spec.rel_path}</p>
            {affected.has(spec.service_name) && (
              <p className="text-red">
                {invalidPaths.has(spec.rel_path) ? "Invalid OpenAPI" : "Invalid OpenAPI in this service"} · {result.imported ? "Publication skipped" : "Blocks publication"}
              </p>
            )}
            {related > 0 && (
              <button type="button" className="py-1 font-medium text-accent hover:underline"
                aria-label={`View source checks for ${spec.rel_path}`}
                onClick={() => jump("checks", "", spec.rel_path)}>
                View {related} source {related === 1 ? "check" : "checks"} for this file &rarr;
              </button>
            )}
          </>
        );
      }
      case "routes": {
        const match = filtered.routes[i];
        return (
          <>
            <h4 className="font-medium text-t1">{match.service_name}</h4>
            <p className="font-mono text-accent">{match.operation}</p>
            {match.route !== match.operation && <p>Registered as <code>{match.route}</code></p>}
            <p>Source <code className="text-t1">{match.location}</code></p>
            <p>Contract <code className="text-t1">{match.spec_path}</code></p>
          </>
        );
      }
      case "snapshots": return <Snapshot snapshot={filtered.snapshots[i]} query={query} />;
      case "callers":
      case "links": return <Dependency edge={filtered[active][i]} />;
      case "checks": return <ScanFinding check={checks[i]} imported={result.imported} />;
      case "nodes": {
        const node = filtered.nodes[i];
        return <ScanNode node={node} imported={imported.has(node.name)} searching={!!query.trim()} />;
      }
    }
  };

  return (
    <div className="space-y-2 text-xs leading-relaxed text-t2 [overflow-wrap:anywhere]">
      {invalidPaths.size > 0 && (
        <div className="rounded-md border-l-2 border-red bg-red-dim px-3 py-2 text-red">
          <p role="alert" className="font-medium">
            {invalidPaths.size} invalid OpenAPI {invalidPaths.size === 1 ? "file" : "files"} · {result.imported ? "Publication skipped" : "Publication blocked"}
            {affected.size > 0 && ` for ${affected.size} ${affected.size === 1 ? "service" : "services"}`}.
          </p>
          <p className="text-t2">
            {published > 0 && `${published} other ${published === 1 ? "contract" : "contracts"} published. `}
            Fix the {invalidPaths.size === 1 ? "file" : "files"} in your project and rescan.{" "}
            <button type="button" className="font-medium text-accent hover:underline" onClick={() => jump("checks", "INVALID_OPENAPI")}>
              Review invalid files
            </button>
          </p>
        </div>
      )}
      {changedSnapshots > 0 && (
        <p className="text-amber">
          {changedSnapshots} client {changedSnapshots === 1 ? "snapshot has" : "snapshots have"} different operations.
          {usedGaps > 0 && ` Client source references ${usedGaps} missing ${usedGaps === 1 ? "operation" : "operations"}.`}{" "}
          <button type="button" className="font-medium text-accent hover:underline" onClick={() => jump("snapshots")}>Compare copies</button>
        </p>
      )}
      <input
        type="search"
        aria-label="Search scan results"
        placeholder="Search operations, files or services"
        className="w-full min-w-0 rounded-md border border-line-strong bg-bg-raised px-2.5 py-2 text-t1 placeholder:text-t3"
        value={query}
        onChange={(event) => setQuery(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "Escape" && query) {
            event.preventDefault();
            setQuery("");
          }
        }}
      />
      <div role="group" aria-label="Scan result categories" className="flex flex-wrap gap-1.5">
        {sections.filter(({ id }) => all[id].length > 0).map(({ id, label }) => (
          <button
            type="button"
            key={id}
            aria-pressed={id === active && !!filtered[id].length}
            disabled={!filtered[id].length}
            onClick={() => select(id)}
            className={cn(
              "rounded-md border px-2 py-1.5 text-[11px] font-medium disabled:opacity-50",
              id === active && filtered[id].length
                ? "border-accent bg-accent-dim text-accent"
                : "border-line-strong bg-bg-raised text-t2 enabled:hover:text-t1",
            )}
          >
            {label} ({filtered[id].length})
          </button>
        ))}
      </div>
      <div ref={results} role="region" aria-label={label} tabIndex={-1} className="space-y-2 rounded-md">
        {active === "checks" && contract && (
          <p>
            Checks for <code className="text-t1">{contract}</code>{" "}
            <button type="button" className="text-accent hover:underline" onClick={() => setContract("")}>All files</button>
          </p>
        )}
        {active === "checks" && (counts.size > 1 || checkCode) ? (
          <select
            className="w-full min-w-0 rounded-md border border-line-strong bg-bg-raised px-2 py-1.5 text-xs text-t1"
            aria-label="Filter source checks"
            value={checkCode}
            onChange={(event) => { setSelected("checks"); setCheckCode(event.target.value); }}
          >
            <option value="">All source checks ({scoped.length})</option>
            {checkCode && !counts.has(checkCode) && <option value={checkCode}>{findingLabel(checkCode)} (0)</option>}
            {Array.from(counts, ([code, n]) => <option value={code} key={code}>{findingLabel(code)} ({n})</option>)}
          </select>
        ) : count > 0 && <p>{guidance[active]}</p>}
        <p className="sr-only" role="status">{label} · {count} results</p>
        {count ? (
          <ResultsList key={JSON.stringify([active, query, checkCode, contract])} label={label} count={count} item={item} />
        ) : (
          <p>No matches.{" "}
            <button type="button" className="text-accent" onClick={() => jump(selected)}>
              {checkCode || contract ? "Clear filters" : "Clear search"}
            </button>
          </p>
        )}
      </div>
      {active === "nodes" && result.codeowners && Object.keys(result.codeowners).length > 0 && (
        <details>
          <summary className="cursor-pointer py-1 text-accent">CODEOWNERS mappings</summary>
          <ul tabIndex={0} aria-label="CODEOWNERS mappings" className="max-h-32 overflow-y-auto font-mono text-[11px]">
            {Object.entries(result.codeowners).map(([pattern, owner]) => <li key={pattern}>{pattern} &rarr; {owner}</li>)}
          </ul>
        </details>
      )}
    </div>
  );
}
