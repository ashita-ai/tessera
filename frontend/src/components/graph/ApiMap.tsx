import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, type GraphNode } from "@/lib/api";
import { ExploreReviewAction } from "./ExploreReviewAction";
import { TraceCode } from "./TraceCode";
import { parseLocation, traceExample, traceSearch } from "@/lib/impact";
import { cachedHealthQuery, initialScanQuery } from "@/lib/explore";
import { apiMap, filterApi, type ApiRow } from "@/lib/apiMap";
import { LoadError } from "@/components/shared/EmptyState";
import { Results } from "./ContractInventory";
import { OperationWatches, WatchButton } from "./OperationWatches";

const columns = "grid gap-2 md:grid-cols-[minmax(0,1fr)_minmax(0,1.6fr)_minmax(0,1fr)_5rem] md:gap-4";
const control = "min-w-0 max-w-full rounded-lg border border-line-strong bg-bg px-3 py-2 text-base text-t1 sm:text-xs";

function ApiPath({ row, providers, canTrace }: { row: ApiRow; canTrace: boolean; providers: Map<string, GraphNode | undefined> }) {
  const [params] = useSearchParams();
  const { provider, operation, interfaceId, callers, target, registration } = row;
  const id = providers.get(provider)?.id;
  const consumers = [...new Set(callers.map(c => c.consumer))];
  const inURL = operation.length <= 200 && !/[?#]/.test(operation);
  const coordinate = (file: string) => canTrace && parseLocation(file)
    ? <Link className="font-mono text-accent hover:underline" to={{ search: traceSearch(params, file) }}>{file}</Link>
    : <code>{file}</code>;
  return (
    <div className={columns}>
      <div>
        {consumers.length ? (
          <details open={callers.length === 1}>
            <summary className="cursor-pointer font-semibold text-t1">
              {consumers.length === 1 ? consumers[0] : consumers.length + " callers"} →
            </summary>
            <ul className="mt-1 max-h-40 space-y-1 overflow-auto">
              {callers.map(c => <li key={JSON.stringify(c)}>
                {consumers.length > 1 && <strong>{c.consumer} · </strong>}{coordinate(c.location)}
              </li>)}
            </ul>
          </details>
        ) : <span className="text-t3">No source caller found</span>}
      </div>
      <div className="space-y-1">
        {id ? <Link className="font-mono font-semibold text-accent hover:underline"
          to={`/services/${encodeURIComponent(id)}` + (inURL ? "?operation=" + encodeURIComponent(operation) : "")}
          state={{ interfaceId, operationQuery: operation }}>{operation} →</Link> : <code>{operation}</code>}
        <p className={row.label === "Outside OpenAPI" ? "text-amber" : "text-t2"}>{row.label}
          {target.spec_path && <> · {coordinate(target.spec_path)}</>}</p>
        {registration && registration !== operation && <p>Registered as <code>{registration}</code></p>}
      </div>
      <div className="space-y-1">
        <Link className="font-semibold text-t1 hover:underline" to={"/contracts?service=" + encodeURIComponent(provider)}>{provider}</Link>
        {row.location && <p>{coordinate(row.location)}</p>}
        {canTrace && row.location && parseLocation(row.location) && operation.includes("{") && row.location.includes(".rs:") &&
          <Link className="inline-block py-1 text-accent hover:underline" to={{ search: traceSearch(params, row.location) }}>Trace handler →</Link>}
      </div>
      <div><WatchButton target={target} /></div>
    </div>
  );
}

export function ApiMap() {
  const scan = useQuery(initialScanQuery);
  const session = useQuery(cachedHealthQuery).data?.explore;
  const traceSession = session?.source === "repository" || session?.source === "workspace" ? session.session_id : undefined;
  const [params, setParams] = useSearchParams();
  const trace = params.get("trace");
  const tracing = traceSession && trace !== null;
  const graph = useQuery({ queryKey: ["topology", ""], queryFn: () => api.topology() });
  const map = useMemo(() => scan.data && apiMap(scan.data, graph.data), [scan.data, graph.data]);
  const service = params.get("service") || "";
  const [query, setQuery] = useState(params.get("operation")?.slice(0, 500) ?? "");
  const [called, setCalled] = useState(false);
  if (scan.error) return <LoadError resource="API map" error={scan.error} retry={() => void scan.refetch()} />;
  if (!scan.isFetchedAfterMount || !map) return <p role="status">Loading operations…</p>;
  const { rows, services, providers } = map;
  const results = filterApi(rows, service, query, called);
  const setService = (name: string) => setParams(name ? { view: "api", service: name } : { view: "api" }, { replace: true });
  const example = tracing ? traceExample(results) ?? traceExample(rows) : undefined;
  function setTrace(value?: string) {
    const next = new URLSearchParams(params);
    if (value === undefined) next.delete("trace");
    else next.set("trace", value);
    setParams(next, { replace: trace !== null && value !== undefined });
  }
  return (
    <div className="space-y-3 text-xs leading-relaxed text-t2 [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
          <h1 className="text-lg font-semibold text-t1">API map</h1>
          {traceSession && <div className="flex gap-1 rounded-lg border border-line bg-bg p-1">
            <button className="rounded-md px-3 py-1.5 font-medium aria-pressed:bg-accent-dim aria-pressed:text-accent" aria-pressed={!tracing} onClick={() => setTrace()}>Operations</button>
            <button className="rounded-md px-3 py-1.5 font-medium aria-pressed:bg-accent-dim aria-pressed:text-accent" aria-pressed={!!tracing} onClick={() => setTrace(trace ?? "")}>Trace code</button>
          </div>}
        </div>
        {session?.review_base && (
          <div role="group" aria-label="Repository changes" className="flex flex-wrap items-center gap-3">
            <ExploreReviewAction session={session} graph={graph.error ? undefined : graph.data} />
          </div>
        )}
      </div>
      {tracing ? <TraceCode key={JSON.stringify([traceSession, trace])} session={traceSession} workspace={session?.source === "workspace"} location={trace} example={example} onTrace={setTrace} /> : <>
        <p>Open an operation to inspect fields. The initial scan shows sample call sites and can miss callers and handlers.{" "}
          {traceSession && (session?.review_head ? "Follow a file link to trace this snapshot." : "File links trace the current files, which may have changed since the scan.")}</p>
        <OperationWatches />
        <section aria-label="API paths" className="rounded-xl border border-line bg-bg-raised">
          <div className="flex flex-wrap items-center gap-3 p-4">
            <input type="search" aria-label="Search API map" placeholder="Operation, service or file" value={query}
              onChange={e => setQuery(e.target.value)} className={control + " grow"} />
            <select aria-label="Calls to or from service" value={service} onChange={e => setService(e.target.value)} className={control}>
              <option value="">All services</option>
              {service && !services.includes(service) && <option value={service}>{service}</option>}
              {services.map(s => <option key={s} value={s}>{s}</option>)}
            </select>
            <label className="flex items-center gap-2"><input type="checkbox" checked={called} onChange={e => setCalled(e.target.checked)} />
              With source callers</label>
            <span role="status">{results.length} of {rows.length} entries</span>
            {(query || called || service) && <button className="py-2 text-accent" onClick={() => { setQuery(""); setCalled(false); setService(""); }}>Clear filters</button>}
          </div>
          {!rows.length ? <p className="border-t border-line p-4">No HTTP handlers or imported spec operations found. A service link alone doesn't identify an operation. <Link to="/contracts" className="text-accent">Check contract coverage →</Link></p> :
            <>
              <div className={columns + " border-t border-line bg-bg px-4 py-2 font-semibold max-md:hidden"}>
                <span>Caller →</span><span>Operation →</span><span>Provider</span>
              </div>
              <Results key={JSON.stringify([service, query, called])} label="API paths" rows={results}
                render={row => <ApiPath row={row} providers={providers} canTrace={!!traceSession} />} />
            </>}
      </section>
      </>}
    </div>
  );
}
