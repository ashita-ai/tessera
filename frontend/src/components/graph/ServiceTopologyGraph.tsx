import { useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type { GraphNode, NodeKind, ServiceGraph } from "@/lib/api";
import { cn, formatCompact, nodeKindColor, nodeKindLabel, normalizeNodeKind } from "@/lib/utils";
import { CloseIcon, FitIcon } from "@/components/shared/Icons";
import { TopologyCanvas, nodeIcons, type CanvasControls } from "./TopologyCanvas";
import { directNeighbors, filterLinks, isObserved, layoutGraph, matchingNodes, type LayoutMode } from "./topologyLayout";

interface Props {
  graph: ServiceGraph;
  selectedNodeId?: string;
  highlightQuery: string;
  onSelectNode: (node?: GraphNode) => void;
  onClearSearch: () => void;
  height?: number;
  emptyState?: ReactNode;
  scanLabel?: string;
}

const kinds: NodeKind[] = ["service", "database", "queue", "external"];
const control = "rounded-md border border-line-strong bg-bg px-2 py-1.5 text-xs text-t2 hover:text-t1";

export function ServiceTopologyGraph({
  graph, selectedNodeId, highlightQuery, onSelectNode, onClearSearch, height = 540, emptyState, scanLabel = "Code scan",
}: Props) {
  const container = useRef<HTMLDivElement>(null);
  const controls = useRef<CanvasControls>(null);
  const [width, setWidth] = useState(0);
  const [mode, setMode] = useState<LayoutMode>("flow");
  const [kind, setKind] = useState("all");
  const [source, setSource] = useState("all");
  const [metrics, setMetrics] = useState(true);
  const [focusId, setFocus] = useState<string>();
  const focus = selectedNodeId ? focusId : undefined;

  useLayoutEffect(() => {
    const element = container.current!;
    const measure = () => setWidth(element.clientWidth);
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    measure();
    return () => observer.disconnect();
  }, []);

  const counts = useMemo(() => {
    const totals: Record<NodeKind, number> = { service: 0, database: 0, queue: 0, external: 0 };
    for (const node of graph.nodes) totals[normalizeNodeKind(node.kind)]++;
    return totals;
  }, [graph.nodes]);

  const isolatedCount = useMemo(() => filterLinks(graph, "isolated").nodes.length, [graph]);
  const { nodes, edges } = useMemo(() => {
    const filtered = filterLinks(graph, source);
    const eligible = filtered.nodes.filter((node) => kind === "all" || normalizeNodeKind(node.kind) === kind);
    const ids = new Set(eligible.map((node) => node.id));
    const links = filtered.edges.filter((edge) => ids.has(edge.consumer_id) && ids.has(edge.producer_id));
    if (!focus) return { nodes: eligible, edges: links };
    const visible = directNeighbors(focus, links);
    return {
      nodes: eligible.filter((node) => visible.has(node.id)),
      edges: links.filter((edge) => edge.consumer_id === focus || edge.producer_id === focus),
    };
  }, [graph, kind, source, focus]);

  const selected = nodes.find((node) => node.id === selectedNodeId);
  const neighbors = useMemo(() => {
    if (!selected) return [];
    const callers = new Set<string>();
    const dependencies = new Set<string>();
    for (const edge of edges) {
      if (edge.producer_id === selected.id) callers.add(edge.consumer_id);
      if (edge.consumer_id === selected.id) dependencies.add(edge.producer_id);
    }
    return [
      { label: "Called by", nodes: nodes.filter((node) => callers.has(node.id)) },
      { label: "Calls", nodes: nodes.filter((node) => dependencies.has(node.id)) },
    ].filter((group) => group.nodes.length);
  }, [selected, nodes, edges]);
  const results = useMemo(() => matchingNodes(nodes, edges, highlightQuery), [nodes, edges, highlightQuery]);
  const matches = highlightQuery.trim() ? new Set(results.map((node) => node.id)) : undefined;
  const selectedIndex = results.findIndex((node) => node.id === selectedNodeId);
  const layout = useMemo(() => layoutGraph(nodes, edges, width, height, mode), [nodes, edges, width, height, mode]);

  const reset = () => {
    setKind("all");
    setSource("all");
    setFocus(undefined);
    onClearSearch();
    onSelectNode();
  };
  const select = (node?: GraphNode) => {
    if (!node || !selectedNodeId) setFocus(undefined);
    onSelectNode(node);
  };
  const jumpTo = (node: GraphNode) => {
    select(node);
    // Wait for the selected-node controls to take their place above the SVG.
    requestAnimationFrame(() => {
      container.current?.scrollIntoView({ block: "start" });
      controls.current?.reveal(node.id);
    });
  };
  const filtered = kind !== "all" || source !== "all" || focus;
  const observed = graph.edges.some(isObserved);

  return (
    <div
      ref={container}
      className="overflow-hidden rounded-xl border border-line bg-bg select-none"
      onKeyDown={(event) => { if (event.key === "Escape") reset(); }}
    >
      {!graph.nodes.length ? (
        <div className="flex items-center justify-center p-3 sm:p-6" style={{ minHeight: height }}>
          {emptyState ?? <p className="text-sm text-t2">No services match this team.</p>}
        </div>
      ) : (
        <>
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line bg-bg-raised p-2">
            <div className="flex flex-wrap items-center gap-2">
              <div role="group" aria-label="Map layout" className="flex rounded-md border border-line-strong bg-bg p-0.5">
                {(["flow", "force"] as const).map((value) => (
                  <button key={value} type="button" aria-pressed={mode === value} onClick={() => setMode(value)}
                    className={cn("rounded px-2.5 py-1 text-xs font-medium", mode === value ? "bg-accent-dim text-accent" : "text-t2 hover:text-t1")}>
                    {value === "flow" ? "Flow" : "Force"}
                  </button>
                ))}
              </div>
              <select aria-label="Node type" className={control} value={kind}
                onChange={(event) => { select(); setKind(event.target.value); }}>
                <option value="all">All nodes ({graph.nodes.length})</option>
                {kinds.map((key) => (
                  <option key={key} value={key} disabled={!counts[key]}>
                    {nodeKindLabel(key)} ({counts[key]})
                  </option>
                ))}
              </select>
              <select aria-label="Connection type" className={control} value={source}
                onChange={(event) => { select(); setSource(event.target.value); }}>
                <option value="all">All links</option>
                {isolatedCount > 0 && (
                  <>
                    <option value="connected">Connected ({graph.nodes.length - isolatedCount})</option>
                    <option value="isolated">Isolated ({isolatedCount})</option>
                  </>
                )}
                <option value="static">{scanLabel}</option>
                <option value="declared">Declared</option>
                <option value="otlp">OTLP traffic</option>
                <option value="undeclared">Undeclared</option>
              </select>
              {observed && (
                <button type="button" className={cn(control, metrics && "text-accent")} aria-pressed={metrics}
                  onClick={() => setMetrics(!metrics)}>Call counts</button>
              )}
            </div>
            <div className="flex items-center gap-1">
              {filtered && <button type="button" onClick={reset} className="px-2 text-xs text-accent hover:underline">Reset</button>}
              <button type="button" className={cn(control, "w-8")} aria-label="Zoom out" onClick={() => controls.current?.zoomBy(0.8)}>−</button>
              <button type="button" className={cn(control, "w-8")} aria-label="Zoom in" onClick={() => controls.current?.zoomBy(1.25)}>+</button>
              <button type="button" className={cn(control, "flex items-center gap-1")} title="Fit graph to view" onClick={() => controls.current?.fit()}>
                <FitIcon className="h-3 w-3" /> Fit
              </button>
            </div>
          </div>
          {(matches || selected) && (
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line bg-accent-dim px-3 py-2 text-xs">
              {matches && (
                <div className="flex min-w-0 flex-wrap items-center gap-2">
                  <span role="status">{matches.size} {matches.size === 1 ? "match" : "matches"}</span>
                  {matches.size > 1 && (
                    <select
                      aria-label="Choose matching node"
                      value={selectedIndex < 0 ? "" : selectedIndex}
                      onChange={(event) => jumpTo(results[Number(event.target.value)])}
                      className={cn(control, "w-44 max-w-full")}
                    >
                      <option value="" disabled>Jump to a node</option>
                      {results.map((node, index) => <option value={index} key={node.id}>{node.name}</option>)}
                    </select>
                  )}
                  {matches.size > 0 ? (
                    <button type="button" className="py-1 text-accent hover:underline"
                      onClick={() => jumpTo(results[(selectedIndex + 1) % results.length])}>
                      {matches.size > 1 ? "Next match" : "Select match"}
                    </button>
                  ) : filtered ? (
                    <button type="button" className="py-1 text-accent hover:underline" onClick={() => {
                      setKind("all");
                      setSource("all");
                      select();
                    }}>
                      Search all nodes
                    </button>
                  ) : null}
                  <button type="button" onClick={onClearSearch} className="py-1 text-t2 hover:text-t1">Clear search</button>
                </div>
              )}
              {selected && (
                <div className="flex min-w-0 flex-auto flex-wrap items-center gap-2">
                  <span role="status" className="min-w-0 flex-auto font-mono text-t1 [overflow-wrap:anywhere]">{selected.name}</span>
                  {neighbors.length > 0 && (
                    <select
                      className={cn(control, "w-40 max-w-full")}
                      aria-label="Jump to a caller or dependency"
                      value=""
                      onChange={(event) => {
                        const node = nodes.find((item) => item.id === event.target.value);
                        if (node) jumpTo(node);
                      }}
                    >
                      <option value="" disabled>Follow a link</option>
                      {neighbors.map((group) => (
                        <optgroup key={group.label} label={`${group.label} (${group.nodes.length})`}>
                          {group.nodes.map((node) => <option key={node.id} value={node.id}>{node.name}</option>)}
                        </optgroup>
                      ))}
                    </select>
                  )}
                  <button type="button" className={control} aria-pressed={!!focus}
                    onClick={() => setFocus(focus ? undefined : selected.id)}>
                    {focus ? "Show all" : "Focus connections"}
                  </button>
                  <button type="button" className={cn(control, "text-accent")} onClick={() => {
                    const panel = document.getElementById("node-inspector");
                    panel?.focus({ preventScroll: true });
                    panel?.scrollIntoView({ block: "nearest" });
                  }}>Inspect</button>
                  <button type="button" aria-label="Clear selection" className="p-1 text-t2 hover:text-t1" onClick={() => select()}>
                    <CloseIcon className="h-4 w-4" />
                  </button>
                </div>
              )}
            </div>
          )}
          {nodes.length > 0 ? (
            width > 0 && (
              <TopologyCanvas
                key={[mode, width, kind, source, focus, graph.nodes.length].join(":")}
                width={width} layout={layout} edges={edges} controls={controls}
                selectedId={selected?.id} matches={matches} metrics={metrics && observed}
                force={mode === "force"} onSelect={select}
              />
            )
          ) : (
            <div className="flex flex-col items-center justify-center gap-2 p-6 text-center text-sm" style={{ minHeight: height }}>
              No nodes match these filters.
              <button type="button" className="text-xs text-accent" onClick={reset}>Show all nodes and links</button>
            </div>
          )}
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-line bg-bg-raised px-3 py-2 text-[11px]">
            <span className="text-t2" role="status">
              {nodes.length} {nodes.length === 1 ? "node" : "nodes"} · {edges.length} {edges.length === 1 ? "link" : "links"}
              {selected && ` · ${formatCompact(selected.observed_calls)} server ${selected.observed_calls === 1 ? "request" : "requests"}`}
              {!filtered && isolatedCount > 0 && ` · ${isolatedCount} isolated`}
            </span>
            <div className="flex flex-wrap items-center gap-3 text-t2">
              {kinds.filter((key) => counts[key]).map((key) => {
                const Icon = nodeIcons[key];
                return (
                  <span key={key} className="inline-flex items-center gap-1">
                    <span style={{ color: nodeKindColor(key) }}><Icon className="h-3.5 w-3.5" /></span>
                    {nodeKindLabel(key)}
                  </span>
                );
              })}
            </div>
          </div>
        </>
      )}
    </div>
  );
}
