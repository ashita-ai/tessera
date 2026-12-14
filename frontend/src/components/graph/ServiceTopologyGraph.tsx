import { useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type { GraphNode, NodeKind, ServiceGraph } from "@/lib/api";
import { cn, formatCompact, nodeKindColor, nodeKindLabel, normalizeNodeKind } from "@/lib/utils";
import { CloseIcon, FitIcon } from "@/components/shared/Icons";
import { TopologyCanvas, nodeIcons, type CanvasControls } from "./TopologyCanvas";
import { directNeighbors, isObserved, layoutGraph, matchesNode, type LayoutMode } from "./topologyLayout";

interface Props {
  graph: ServiceGraph;
  selectedNodeId?: string;
  highlightQuery: string;
  onSelectNode: (node?: GraphNode) => void;
  onClearSearch: () => void;
  height?: number;
  emptyState?: ReactNode;
}

const kinds: NodeKind[] = ["service", "database", "queue", "external"];
const control = "rounded-md border border-line-strong bg-bg px-2 py-1.5 text-xs text-t2 hover:text-t1";

export function ServiceTopologyGraph({
  graph, selectedNodeId, highlightQuery, onSelectNode, onClearSearch, height = 540, emptyState,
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

  const { nodes, edges } = useMemo(() => {
    const eligible = graph.nodes.filter((node) => kind === "all" || normalizeNodeKind(node.kind) === kind);
    const ids = new Set(eligible.map((node) => node.id));
    const links = graph.edges.filter((edge) => {
      if (!ids.has(edge.consumer_id) || !ids.has(edge.producer_id)) return false;
      if (source === "all") return true;
      if (source === "undeclared") return edge.undeclared;
      return source === "otlp" ? isObserved(edge) : edge.sources?.includes(source);
    });
    if (focus) {
      const visible = directNeighbors(focus, links);
      return {
        nodes: eligible.filter((node) => visible.has(node.id)),
        edges: links.filter((edge) => edge.consumer_id === focus || edge.producer_id === focus),
      };
    }
    if (source === "all") return { nodes: eligible, edges: links };
    const connected = new Set(links.flatMap((edge) => [edge.consumer_id, edge.producer_id]));
    return { nodes: eligible.filter((node) => connected.has(node.id)), edges: links };
  }, [graph, kind, source, focus]);

  const selected = nodes.find((node) => node.id === selectedNodeId);
  const matches = highlightQuery.trim()
    ? new Set(nodes.filter((node) => matchesNode(node, highlightQuery)).map((node) => node.id))
    : undefined;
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
                <option value="static">Code scan</option>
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
                <div className="flex items-center gap-2" role="status">
                  <span>{matches.size} {matches.size === 1 ? "match" : "matches"}</span>
                  {!!matches.size && (
                    <button type="button" className="text-accent hover:underline" onClick={() => {
                      const results = nodes.filter((node) => matches.has(node.id));
                      const index = results.findIndex((node) => node.id === selectedNodeId);
                      select(results[(index + 1) % results.length]);
                    }}>
                      {matches.size > 1 ? "Next match" : "Select match"}
                    </button>
                  )}
                  <button type="button" onClick={onClearSearch} className="text-t2 hover:text-t1">Clear search</button>
                </div>
              )}
              {selected && (
                <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
                  <span className="min-w-0 flex-auto font-mono text-t1 [overflow-wrap:anywhere]">{selected.name}</span>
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
              {selected && ` · ${formatCompact(selected.observed_calls)} observed calls`}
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
