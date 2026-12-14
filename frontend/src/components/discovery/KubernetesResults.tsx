import { useState } from "react";
import { Link } from "react-router-dom";
import type { InfraDiscoveryNode, InfraDiscoveryResponse } from "@/lib/api";
import { kubernetesResults, serviceAliases } from "@/lib/kubernetes";
import { cn } from "@/lib/utils";
import { NodeKindBadge } from "@/components/shared/Badges";

function Workload({ node }: { node: InfraDiscoveryNode }) {
  const aliases = serviceAliases(node);
  const envCount = node.env_vars?.length ?? node.runtime_needs?.env_vars?.length ?? 0;
  return (
    <li className="space-y-1 p-3">
      <div className="flex flex-wrap items-center gap-2">
        <code className="font-semibold text-t1">{node.name}</code>
        <NodeKindBadge kind={node.kind} />
        {node.workload_kind && <span>{node.workload_kind}</span>}
      </div>
      {node.namespace && <p>Namespace <code className="text-t1">{node.namespace}</code></p>}
      {aliases.length > 0 && (
        <p>Service {aliases.length === 1 ? "alias" : "aliases"} <code className="text-accent">{aliases.join(", ")}</code></p>
      )}
      {node.image && <p className="font-mono text-[11px] text-t3">{node.image}</p>}
      <div className="flex flex-wrap gap-x-3 gap-y-1 text-[11px] empty:hidden">
        {envCount > 0 && <span>Environment variables · {envCount}</span>}
        {node.secret_refs !== undefined && <span>Secret references · {node.secret_refs}</span>}
        {node.config_map_refs !== undefined && <span>ConfigMap references · {node.config_map_refs}</span>}
      </div>
    </li>
  );
}

export function KubernetesResults({ result }: { result: InfraDiscoveryResponse }) {
  const [query, setQuery] = useState("");
  const [showLinks, setShowLinks] = useState(false);
  const { nodes, edges, namespaces, hasAliases, hasReferences } = kubernetesResults(result, query);
  const linksActive = !!edges.length && (showLinks || !nodes.length);
  const warnings = result.warnings ?? [];
  return (
    <section aria-label="Kubernetes results" className="space-y-3 rounded-lg border border-line bg-bg p-3 text-xs leading-relaxed text-t2 [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center justify-between gap-1">
        <h3 className="font-semibold text-t1">{result.imported ? "Kubernetes import" : "Kubernetes preview"}</h3>
        {namespaces > 0 && <span>{namespaces} {namespaces === 1 ? "namespace" : "namespaces"}</span>}
      </div>
      {warnings.length > 0 && (
        <ul role="alert" className="max-h-40 space-y-1 overflow-auto rounded-md border border-amber/30 bg-amber-dim px-3 py-2 text-amber">
          {warnings.map((warning, i) => <li key={i}>{warning}</li>)}
        </ul>
      )}
      {!result.nodes?.length ? (
        <p role="status">No workloads found. Check the server context, namespace and read permissions.</p>
      ) : (
        <>
          <div className="space-y-1">
            {(hasAliases || namespaces > 1) && (
              <p>
                {hasAliases && "Service aliases share a node with their workload. "}
                {namespaces > 1 && "Repeated workload names include the namespace to keep them distinct."}
              </p>
            )}
            {hasReferences && !warnings.length && (
              <p>Secret and ConfigMap counts cover environment references only. Their values stay unread, so some links may be hidden.</p>
            )}
            <p>
              {result.edges?.length ? "Links are inferred from configuration." : "No links were inferred from configuration."}{" "}
              <Link to="/discovery#otlp" className="text-accent hover:underline">Connect traces</Link> to verify actual calls.
            </p>
          </div>
          <input
            type="search"
            aria-label="Search Kubernetes results"
            placeholder="Find a workload, alias, namespace or link"
            className="block w-full rounded-md border border-line-strong bg-bg-raised px-2 py-1.5 text-t1 placeholder:text-t3"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
          />
          <p role="status" className="sr-only">
            {nodes.length} nodes and {edges.length} inferred links in these results.
          </p>
          <div role="group" aria-label="Kubernetes result type" className="flex flex-wrap gap-2">
            {[
              { title: "Nodes", links: false, count: nodes.length },
              { title: "Inferred links", links: true, count: edges.length },
            ].map(({ title, links, count }) => (
              <button
                key={title}
                type="button"
                disabled={!count}
                aria-pressed={!!count && linksActive === links}
                onClick={() => setShowLinks(links)}
                className={cn(
                  "rounded-md border px-2 py-1.5 font-medium disabled:opacity-50",
                  count && linksActive === links ? "border-accent/40 bg-accent-dim text-accent" : "border-line-strong text-t2",
                )}
              >
                {title} ({count})
              </button>
            ))}
          </div>
          {nodes.length || edges.length ? (
            <ul key={(linksActive ? "links" : "nodes") + query}
              tabIndex={0} aria-label={linksActive ? "Inferred Kubernetes links" : "Kubernetes nodes"}
              className="max-h-72 divide-y divide-line overflow-y-auto rounded-md border border-line bg-bg-raised">
              {linksActive ? edges.map((edge, i) => (
                <li key={i} className="space-y-1 p-3">
                  <p className="font-mono text-t1">{edge.consumer} &rarr; {edge.producer}</p>
                  {(edge.evidence || edge.reason || edge.source) && (
                    <p>Evidence <code className="text-accent">{edge.evidence || edge.reason || edge.source}</code></p>
                  )}
                </li>
              )) : nodes.map((node, i) => <Workload key={i} node={node} />)}
            </ul>
          ) : (
            <p role="status">
              No matching workloads or links.{" "}
              <button type="button" className="text-accent" onClick={() => setQuery("")}>Clear search</button>
            </p>
          )}
        </>
      )}
    </section>
  );
}
