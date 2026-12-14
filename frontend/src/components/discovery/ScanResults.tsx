import { useMemo, useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import type {
  ClientSnapshot, DiscoveredService, DiscoverScanResult, ImplementationFinding, InferredDepInfo,
} from "@/lib/api";
import {
  findingLabel, initialSection, scanReport, serviceNeeds, skipsPublication, snapshotChanged, snapshotGaps, type ScanSection,
} from "@/lib/scanReport";
import { cn } from "@/lib/utils";
import { LanguageBadge, NodeKindBadge, ProtocolBadge } from "@/components/shared/Badges";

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
  snapshots: "These bundled copies belong to clients. Compare them with the server before regenerating clients.",
  callers: "Each entry connects a caller to a specific operation. Verify the file and line or manifest before relying on inferred usage.",
  routes: "Source registrations matched by method and path to one OpenAPI operation. Use traces to confirm actual calls.",
  links: "These connections have no specific operation. Register known calls or connect traces to narrow the impact of a change.",
  checks: "Static source checks are advisory except where an invalid specification prevents publication.",
  nodes: "Inspect the services and infrastructure detected in this project.",
};

function Snapshot({ snapshot, query }: { snapshot: ClientSnapshot; query: string }) {
  const term = query.toLowerCase().trim();
  return (
    <>
      <h4 className="font-semibold text-t1">{snapshot.consumer} uses {snapshot.producer}</h4>
      <p>Client <code className="text-t1">{snapshot.rel_path}</code></p>
      <p>Server <code className="text-t1">{snapshot.producer_path}</code></p>
      {snapshotChanged(snapshot) ? (
        snapshotGaps(snapshot).map(({ label, ops }) => {
          if (!ops?.length) return null;
          const matched = term ? ops.filter((op) => op.toLowerCase().includes(term)) : [];
          return (
            <details key={label} open={matched.length > 0 || ops.length <= 3}>
              <summary className="cursor-pointer py-1 font-medium text-amber">
                {label} ({ops.length})
              </summary>
              <ul className="max-h-36 space-y-1 overflow-y-auto pl-2 font-mono text-[11px] text-t1">
                {(matched.length ? matched : ops).map((op) => <li key={op}>{op}</li>)}
              </ul>
              {matched.length > 0 && matched.length < ops.length && <p>Showing {matched.length} matching operations.</p>}
            </details>
          );
        })
      ) : (
        <p className="text-green">Operation lists match.</p>
      )}
    </>
  );
}

function Finding({ finding, imported }: { finding: ImplementationFinding; imported: boolean }) {
  const invalid = skipsPublication(finding);
  return (
    <>
      <h4 className="flex flex-wrap items-center gap-1.5 font-medium text-t1">
        <span className={cn("rounded px-1.5 py-0.5 text-[11px]", invalid ? "bg-red-dim text-red" : "bg-amber-dim text-amber")}>
          {invalid ? (imported ? "Publication skipped" : "Blocks publication") : "Advisory"}
        </span>
        {findingLabel(finding.code)}
      </h4>
      <p className="font-mono text-[11px] text-t1">{finding.service_name} {finding.operation}</p>
      <p>{finding.message}</p>
      {finding.location && <p>Source <code className="text-t1">{finding.location}</code></p>}
      {finding.spec_path && <p>Contract <code className="text-t1">{finding.spec_path}</code></p>}
    </>
  );
}

function Dependency({ edge }: { edge: InferredDepInfo }) {
  return (
    <>
      <h4 className="font-medium text-t1">{edge.consumer} &rarr; {edge.producer}</h4>
      {edge.operation_key && edge.operation_key !== "*" && (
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
function ResultsList({ count, item }: { count: number; item: (index: number) => ReactNode }) {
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
      <ul key={page} className="max-h-80 divide-y divide-line overflow-y-auto rounded-lg border border-line bg-bg-raised">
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
  const filtered = useMemo(() => query.trim() ? scanReport(result, query) : all, [all, query, result]);
  const active = filtered[selected].length ? selected : initialSection(filtered);
  const invalid = all.checks.filter(skipsPublication);
  const changedSnapshots = all.snapshots.filter(snapshotChanged).length;
  const imported = new Set(result.report?.services_discovered ?? []);

  const item = (i: number) => {
    switch (active) {
      case "contracts": {
        const spec = filtered.contracts[i];
        return (
          <>
            <h4 className="flex flex-wrap items-center gap-1.5 font-medium text-t1">
              {spec.service_name} / {spec.interface_name} <ProtocolBadge protocol={spec.protocol} />
            </h4>
            <p className="font-mono text-[11px]">{spec.rel_path}</p>
            {invalid.some((f) => f.service_name === spec.service_name && f.spec_path === spec.rel_path) && (
              <span className="text-red">Invalid OpenAPI · {result.imported ? "Publication skipped" : "Blocks publication"}</span>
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
      case "checks": return <Finding finding={filtered.checks[i]} imported={result.imported} />;
      case "nodes": {
        const node = filtered.nodes[i];
        return <ScanNode node={node} imported={imported.has(node.name)} searching={!!query.trim()} />;
      }
    }
  };

  return (
    <div className="space-y-2 text-xs leading-relaxed text-t2 [overflow-wrap:anywhere]">
      {invalid.length > 0 && (
        <p role="alert" className="rounded-md border border-red/30 bg-red-dim px-3 py-2 text-red">
          {invalid.length} invalid OpenAPI {invalid.length === 1 ? "file" : "files"}. Scan &amp; Map skips publication
          of invalid contracts. Fix the errors in Source checks and rescan.
        </p>
      )}
      {changedSnapshots > 0 && (
        <p className="text-amber">
          {changedSnapshots} client {changedSnapshots === 1 ? "snapshot has" : "snapshots have"} different operations.
          <button type="button" className="ml-1 font-medium text-accent hover:underline" onClick={() => {
            setQuery("");
            setSelected("snapshots");
          }}>Compare copies</button>
        </p>
      )}
      <input
        type="search"
        aria-label="Search scan results"
        placeholder="Search operations, files or services"
        className="w-full min-w-0 rounded-md border border-line-strong bg-bg-raised px-2.5 py-2 text-t1 placeholder:text-t3"
        value={query}
        onChange={(event) => setQuery(event.target.value)}
      />
      <div role="group" aria-label="Scan result categories" className="flex flex-wrap gap-1.5">
        {sections.filter(({ id }) => all[id].length > 0).map(({ id, label }) => (
          <button
            type="button"
            key={id}
            aria-pressed={id === active && !!filtered[id].length}
            disabled={!filtered[id].length}
            onClick={() => setSelected(id)}
            className={cn(
              "rounded-md border px-2 py-1.5 text-[11px] font-medium disabled:opacity-50",
              id === active && filtered[id].length
                ? "border-accent/40 bg-accent-dim text-accent"
                : "border-line-strong bg-bg-raised text-t2 enabled:hover:text-t1",
            )}
          >
            {label} ({filtered[id].length})
          </button>
        ))}
      </div>
      {filtered[active].length ? (
        <>
          <p role="status">{guidance[active]}</p>
          <ResultsList key={active + query} count={filtered[active].length} item={item} />
        </>
      ) : (
        <p role="status">No matches. <button type="button" className="text-accent" onClick={() => setQuery("")}>Clear search</button></p>
      )}
      {active === "nodes" && result.codeowners && Object.keys(result.codeowners).length > 0 && (
        <details>
          <summary className="cursor-pointer py-1 text-accent">CODEOWNERS mappings</summary>
          <ul className="max-h-32 overflow-y-auto font-mono text-[11px]">
            {Object.entries(result.codeowners).map(([pattern, owner]) => <li key={pattern}>{pattern} &rarr; {owner}</li>)}
          </ul>
        </details>
      )}
    </div>
  );
}
