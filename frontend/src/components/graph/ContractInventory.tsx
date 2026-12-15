import { useMemo, useState, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router-dom";
import type { DiscoverScanResult, GraphNode, ServiceGraph } from "@/lib/api";
import { contractInventory, filterInventoryRoutes, type Coverage, type InventoryRoute } from "@/lib/contractInventory";
import { snapshotChanged, snapshotComparison } from "@/lib/scanReport";
import { cn } from "@/lib/utils";
import { ProtocolBadge } from "@/components/shared/Badges";
import { watchTarget } from "@/lib/operationWatches";
import { OperationWatches, WatchButton } from "./OperationWatches";
import { ScanFinding } from "@/components/discovery/ScanFinding";

type Inventory = ReturnType<typeof contractInventory>;

const panel = "min-w-0 rounded-xl border border-line bg-bg-raised";
const search = "min-h-9 w-full rounded-lg border border-line-strong bg-bg px-3 text-base text-t1 placeholder:text-t3 sm:max-w-sm sm:text-xs";
const link = "font-medium text-accent hover:underline";
const labels = { all: "All", outside: "Outside OpenAPI", matched: "Matched", unverified: "Unverified" };

function servicePath(node: GraphNode) {
  return `/services/${encodeURIComponent(node.id)}`;
}

export function Results<T>({ rows, label, render, size = 10 }: {
  rows: T[]; label: string; render: (row: T) => ReactNode; size?: number;
}) {
  const [page, setPage] = useState(0);
  const current = Math.min(page, Math.ceil(rows.length / size) - 1);
  const start = current * size;
  const end = Math.min(start + size, rows.length);
  if (!rows.length) return <p role="status" className="p-4 text-t2">No matching {label}.</p>;
  return (
    <>
      {rows.length > size && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-line px-4 py-1 text-t2">
          <span role="status">{start + 1}–{end} of {rows.length} {label}</span>
          <div className="flex gap-4">
            <button type="button" disabled={!current} onClick={() => setPage(current - 1)}
              className="py-2 text-accent disabled:text-t3">Previous</button>
            <button type="button" disabled={end === rows.length} onClick={() => setPage(current + 1)}
              className="py-2 text-accent disabled:text-t3">Next</button>
          </div>
        </div>
      )}
      <ul key={current} aria-label={label} className="divide-y divide-line border-t border-line">
        {rows.slice(start, end).map((row, i) => (
          <li className="space-y-1 px-4 py-3" key={i}>{render(row)}</li>
        ))}
      </ul>
    </>
  );
}

function Contract({ spec }: { spec: Inventory["contracts"][number] }) {
  const { provider, skipped, copies } = spec;
  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <ProtocolBadge protocol={spec.protocol} />
          <span className="font-mono font-semibold text-t1">{spec.service_name}</span>
          <span className="font-mono">{spec.interface_name}</span>
          {skipped && <span className="font-medium text-red">Publication skipped</span>}
          {spec.inferred && <span className="text-amber">Draft inferred from routes</span>}
        </div>
        {provider && (
          <Link to={servicePath(provider)} className={link}>
            {skipped ? "Open provider" : "View operations"}
            <span className="sr-only"> for {spec.service_name}</span> →
          </Link>
        )}
      </div>
      {!spec.inferred && <p><code className="select-all">{spec.rel_path}</code></p>}
      {spec.matched > 0 && <p>{spec.matched} source {spec.matched === 1 ? "route matches" : "routes match"} this file</p>}
      {copies.length > 0 && (
        <details>
          <summary className="cursor-pointer py-1 text-accent">
            {copies.length} bundled client {copies.length === 1 ? "copy" : "copies"}
            {copies.some(snapshotChanged) && <span className="text-amber"> · Different operation lists</span>}
          </summary>
          <p className="text-t3">A bundled copy alone does not establish which operations the client calls.</p>
          <ul className="mt-1 max-h-40 space-y-1 overflow-auto">
            {copies.map((copy, i) => (
              <li key={i}>
                <strong>{copy.consumer}</strong> bundles <code>{copy.rel_path}</code>
                {snapshotComparison(copy) && ` · ${snapshotComparison(copy)}`}
              </li>
            ))}
          </ul>
        </details>
      )}
    </>
  );
}

function ServerContracts({ inventory, imported }: { inventory: Inventory; imported: boolean }) {
  const { contracts, checks } = inventory;
  const drafts = contracts.filter(c => c.inferred).length;
  const files = contracts.length - drafts;
  const [query, setQuery] = useState("");
  const term = query.trim().toLowerCase();
  const rows = contracts.filter(spec => !term || [spec.service_name, spec.rel_path, spec.interface_name, spec.protocol]
    .some(value => value.toLowerCase().includes(term)));
  return (
    <section aria-label="Server contracts" className={panel}>
      <div className="flex flex-wrap items-center justify-between gap-2 p-4">
        <h2 className="text-base font-semibold text-t1">
          Server contracts · {files} {files === 1 ? "file" : "files"}
          {drafts > 0 && <span className="font-normal text-t2"> · {drafts} inferred {drafts === 1 ? "draft" : "drafts"}</span>}
        </h2>
        {contracts.length > 5 && (
          <input type="search" className={search} value={query} onChange={e => setQuery(e.target.value)}
            aria-label="Search server contracts" placeholder="Provider, interface, protocol or file" />
        )}
      </div>
      {contracts.length ? (
        <Results key={query} rows={rows} label="contracts" size={5} render={spec => <Contract spec={spec} />} />
      ) : (
        <p className="px-4 pb-4">No server contract found. Include the provider’s OpenAPI, GraphQL SDL or .proto file in the scan.</p>
      )}
      {checks.length > 0 && (
        <details className="border-t border-line" open={checks.length === 1}>
          <summary className="cursor-pointer px-4 py-3 font-medium text-amber">
            {checks.length} contract {checks.length === 1 ? "check" : "checks"} to review
          </summary>
          <Results rows={checks} label="checks" size={5} render={check => <ScanFinding check={check} imported={imported} />} />
        </details>
      )}
    </section>
  );
}

function RouteRow({ route, provider, watchable }: { route: InventoryRoute; provider?: GraphNode; watchable: boolean }) {
  const { operation, registration, location, spec, coverage, callers } = route;
  const consumers = [...new Set(callers.map(c => c.consumer))];
  // Keep unusually long keys and query strings out of URLs and referrers.
  const inURL = operation.length <= 200 && !/[?#]/.test(operation);
  return (
    <div className="grid min-w-0 items-start gap-2 md:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
      <div className="min-w-0 space-y-1">
        <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
          <span className={cn("text-2xs font-semibold", coverage === "outside" ? "text-amber" : "text-t2")}>
            {labels[coverage]}
          </span>
          {provider ? (
            <Link to={servicePath(provider) + (inURL ? `?operation=${encodeURIComponent(operation)}` : "")}
              state={inURL ? undefined : { operationQuery: operation }}
              className={cn(link, "font-mono")}>
              {operation}<span className="sr-only"> on {route.provider}</span> →
            </Link>
          ) : <code className="text-t1">{operation}</code>}
          {watchable && <WatchButton target={watchTarget(route)} />}
        </div>
        <p>{route.provider}{location && <> · <code className="select-all">{location}</code></>}</p>
        {registration !== operation && <p>Registered as <code>{registration}</code></p>}
        {spec && coverage === "matched" && <p className="text-t3">OpenAPI · <code>{spec}</code></p>}
      </div>
      {callers.length ? (
        <details className="min-w-0" open={callers.length === 1}>
          <summary className="cursor-pointer font-medium text-t1">
            {consumers.length === 1 ? `Caller · ${consumers[0]}` : `${consumers.length} source callers`}
          </summary>
          <ul className="mt-1 max-h-48 space-y-1 overflow-auto">
            {callers.map(c => (
              <li key={JSON.stringify(c)}>
                {consumers.length > 1 && <>{c.consumer} · </>}<code className="select-all">{c.location}</code>
              </li>
            ))}
          </ul>
        </details>
      ) : <p className="text-t3">No source caller found</p>}
    </div>
  );
}

function SourceRoutes({ inventory, watchable, operation }: { inventory: Inventory; watchable: boolean; operation: string }) {
  const { counts, routes, providers } = inventory;
  const [query, setQuery] = useState(operation);
  const [coverage, setCoverage] = useState<Coverage | "all">("all");
  const [withCallers, setWithCallers] = useState(false);
  const rows = filterInventoryRoutes(routes, query, coverage, withCallers);
  const tabs = ["all", "outside", "matched", "unverified"] as const;
  return (
    <section aria-label="HTTP routes in source" className={panel}>
      <div className="space-y-3 p-4">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div>
            <h2 className="text-base font-semibold text-t1">HTTP routes in source</h2>
            {counts.outside > 0 && (
              <p className="mt-1">
                <strong className="text-amber">{counts.outsideWithCallers} of {counts.outside}</strong> routes outside OpenAPI have callers in source.
                {" "}Check which belong in the contract.
              </p>
            )}
          </div>
          <input type="search" value={query} onChange={e => setQuery(e.target.value)}
            className={search} aria-label="Search HTTP routes" placeholder="Route, provider, caller or file" />
        </div>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div role="group" aria-label="OpenAPI match" className="flex flex-wrap gap-1">
            {tabs.map(tab => {
              const count = tab === "all" ? routes.length : counts[tab];
              if (tab === "unverified" && !count) return null;
              return (
                <button key={tab} type="button" aria-pressed={coverage === tab} onClick={() => setCoverage(tab)}
                  className={cn("rounded-lg border px-2.5 py-2 font-medium",
                    coverage === tab ? "border-accent/40 bg-accent-dim text-accent" : "border-transparent hover:bg-bg-hover")}>
                  {labels[tab]} · {count}
                </button>
              );
            })}
          </div>
          <label className="flex cursor-pointer items-center gap-2 py-1.5">
            <input type="checkbox" checked={withCallers} onChange={e => setWithCallers(e.target.checked)} />
            With source callers · {counts.withCallers}
          </label>
        </div>
        <p className="text-t3">
          Matches compare method and path only. Static scans can miss routes and callers. Use traces to confirm traffic.
          {counts.unverified > 0 && " Unverified routes lack a conclusive OpenAPI comparison."}
        </p>
        {(query || coverage !== "all" || withCallers) && (
          <div className="flex items-center gap-3">
            <span role="status">{rows.length} of {routes.length} routes</span>
            <button type="button" className={link} onClick={() => { setQuery(""); setCoverage("all"); setWithCallers(false); }}>
              Clear filters
            </button>
          </div>
        )}
      </div>
      <Results key={JSON.stringify([query, coverage, withCallers])} rows={rows} label="routes"
        render={route => <RouteRow route={route} provider={providers.get(route.provider)} watchable={watchable} />} />
    </section>
  );
}

interface Props {
  scan: DiscoverScanResult;
  graph?: ServiceGraph;
  watchable?: boolean;
  provider?: string;
}

export function ContractInventory({ scan, graph, watchable = false, provider }: Props) {
  const [params] = useSearchParams();
  const operation = params.get("operation")?.slice(0, 500) ?? "";
  // Scope the source material before computing counts. Keep dependencies
  // from other services so that inbound callers remain visible.
  const inventory = useMemo(() => contractInventory(provider ? {
    ...scan,
    services: scan.services?.filter(service => service.name === provider),
    specs: scan.specs?.filter(spec => spec.service_name === provider),
    route_matches: scan.route_matches?.filter(route => route.service_name === provider),
    implementation_findings: scan.implementation_findings?.filter(check => check.service_name === provider),
  } : scan, graph), [scan, graph, provider]);
  return (
    <div className="space-y-4 text-xs text-t2 [overflow-wrap:anywhere]">
      {watchable && <OperationWatches />}
      <ServerContracts key={provider} inventory={inventory} imported={scan.imported} />
      {inventory.routes.length > 0 && (
        <SourceRoutes key={JSON.stringify([provider, operation])}
          inventory={inventory} watchable={watchable} operation={operation} />
      )}
    </div>
  );
}
