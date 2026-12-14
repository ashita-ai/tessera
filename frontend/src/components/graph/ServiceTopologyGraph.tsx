import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import * as d3 from "d3";
import type { GraphEdge, GraphNode, NodeKind, ServiceGraph } from "@/lib/api";
import {
  cn,
  formatCompact,
  formatErrorRate,
  formatLatency,
  getNodeColor,
  getTeamColor,
  nodeKindColor,
  nodeKindLabel,
  normalizeNodeKind,
  protocolColor,
  protocolLabel,
} from "@/lib/utils";
import { FitIcon } from "@/components/shared/Icons";
import { LanguageBadge, NodeKindBadge } from "@/components/shared/Badges";

type LayoutMode = "flow" | "force";
type EdgeFilter = "all" | "otlp" | "undeclared";
type KindFilter = "all" | NodeKind;

interface SimNode extends d3.SimulationNodeDatum {
  data: GraphNode;
  layer: number;
  baseX: number;
  baseY: number;
}

interface SimEdge {
  source: SimNode;
  target: SimNode;
  data: GraphEdge;
  hasReverse: boolean;
  edgeIndex: number;
}

interface Props {
  graph: ServiceGraph;
  selectedNodeId?: string | null;
  highlightQuery?: string;
  onSelectNode?: (node: GraphNode) => void;
  height?: number;
  className?: string;
  emptyState?: ReactNode;
}

function hexPath(r: number): string {
  const pts: string[] = [];
  for (let i = 0; i < 6; i++) {
    const angle = (Math.PI / 180) * (60 * i - 30);
    pts.push(`${(r * Math.cos(angle)).toFixed(2)},${(r * Math.sin(angle)).toFixed(2)}`);
  }
  return `M ${pts.join(" L ")} Z`;
}

// Crisp 16x16 centered protocol vector paths drawn inside the obsidian node core
function protocolVectorPath(protocols: string[]): string {
  const primary = (protocols[0] || "openapi").toLowerCase();
  switch (primary) {
    case "grpc":
      // Hex / binary stream emblem
      return "M0,-5.5 L4.8,-2.75 L4.8,2.75 L0,5.5 L-4.8,2.75 L-4.8,-2.75 Z M-2,-1.2 L2,-1.2 M-2,1.2 L2,1.2";
    case "graphql":
      // GraphQL triangle + vertices
      return "M0,-5.5 L4.8,3.6 L-4.8,3.6 Z M0,-2.2 L2,1.6 L-2,1.6 Z";
    case "asyncapi":
      // Event wave
      return "M-5.5,0 L-2.5,0 L-1,-3.8 L1,3.8 L2.5,0 L5.5,0";
    default:
      // OpenAPI / HTTP bracket + endpoint node
      return "M-4.8,-3.2 L-1.8,0 L-4.8,3.2 M4.8,-3.2 L1.8,0 L4.8,3.2 M0,-2.4 L0,2.4";
  }
}

/** Compute clean left-to-right topological layers (consumers left -> producers right) */
function computeFlowLayers(nodes: GraphNode[], edges: GraphEdge[]): Map<string, number> {
  const inDegree = new Map<string, number>();
  const outgoing = new Map<string, string[]>();
  const idSet = new Set(nodes.map((n) => n.id));

  for (const n of nodes) {
    inDegree.set(n.id, 0);
    outgoing.set(n.id, []);
  }
  for (const e of edges) {
    if (!idSet.has(e.consumer_id) || !idSet.has(e.producer_id) || e.consumer_id === e.producer_id) continue;
    outgoing.get(e.consumer_id)!.push(e.producer_id);
    inDegree.set(e.producer_id, (inDegree.get(e.producer_id) ?? 0) + 1);
  }

  const layer = new Map<string, number>();
  const queue: string[] = [];
  for (const n of nodes) {
    if ((inDegree.get(n.id) ?? 0) === 0) {
      layer.set(n.id, 0);
      queue.push(n.id);
    }
  }

  // Topological longest-path relaxation (guarded against cycles)
  const visits = new Map<string, number>();
  while (queue.length > 0) {
    const u = queue.shift()!;
    const uLayer = layer.get(u) ?? 0;
    for (const v of outgoing.get(u) ?? []) {
      const nextLayer = uLayer + 1;
      const count = (visits.get(v) ?? 0) + 1;
      if (count > nodes.length) continue; // break cycles cleanly
      visits.set(v, count);
      if (nextLayer > (layer.get(v) ?? -1)) {
        layer.set(v, nextLayer);
        queue.push(v);
      }
    }
  }

  // Fallback for any disconnected cycle members
  for (const n of nodes) {
    if (!layer.has(n.id)) layer.set(n.id, 0);
  }
  return layer;
}

/** Quadratic Bezier curve geometry between two node centers, trimmed cleanly to node rims */
function computeEdgeCurve(sx: number, sy: number, tx: number, ty: number, curveOffset: number, rStart = 25, rEnd = 28) {
  const dx = tx - sx;
  const dy = ty - sy;
  const dist = Math.hypot(dx, dy) || 1;
  const ux = dx / dist;
  const uy = dy / dist;

  // Normal vector for arc curvature
  const nx = -uy;
  const ny = ux;

  const mx = (sx + tx) / 2 + nx * curveOffset;
  const my = (sy + ty) / 2 + ny * curveOffset;

  // Trim start/end along tangent toward control point so arrow lands crisply on outer ring
  const sdx = mx - sx;
  const sdy = my - sy;
  const sLen = Math.hypot(sdx, sdy) || 1;
  const x1 = sx + (sdx / sLen) * rStart;
  const y1 = sy + (sdy / sLen) * rStart;

  const tdx = tx - mx;
  const tdy = ty - my;
  const tLen = Math.hypot(tdx, tdy) || 1;
  const x2 = tx - (tdx / tLen) * rEnd;
  const y2 = ty - (tdy / tLen) * rEnd;

  // True midpoint on quadratic Bezier at t = 0.5
  const midX = 0.25 * x1 + 0.5 * mx + 0.25 * x2;
  const midY = 0.25 * y1 + 0.5 * my + 0.25 * y2;

  return {
    path: `M ${x1.toFixed(1)} ${y1.toFixed(1)} Q ${mx.toFixed(1)} ${my.toFixed(1)} ${x2.toFixed(1)} ${y2.toFixed(1)}`,
    midX,
    midY,
  };
}

export function ServiceTopologyGraph({
  graph,
  selectedNodeId,
  highlightQuery = "",
  onSelectNode,
  height = 540,
  className,
  emptyState,
}: Props) {
  const containerRef = useRef<HTMLDivElement>(null);
  const svgRef = useRef<SVGSVGElement>(null);
  const zoomBehaviorRef = useRef<d3.ZoomBehavior<SVGSVGElement, unknown> | null>(null);
  const fitViewRef = useRef<(() => void) | null>(null);

  const [layoutMode, setLayoutMode] = useState<LayoutMode>("flow");
  const [kindFilter, setKindFilter] = useState<KindFilter>("all");
  const [edgeFilter, setEdgeFilter] = useState<EdgeFilter>("all");
  const [showMetrics, setShowMetrics] = useState(true);
  const [dimensions, setDimensions] = useState({ width: 920, height });
  const [hoveredNode, setHoveredNode] = useState<{
    node: GraphNode;
    x: number;
    y: number;
  } | null>(null);

  // Measure container cleanly
  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const update = () => {
      const rect = el.getBoundingClientRect();
      if (rect.width > 0) {
        setDimensions({ width: rect.width, height: rect.height || height });
      }
    };
    update();
    const ro = new ResizeObserver(update);
    ro.observe(el);
    return () => ro.disconnect();
  }, [height]);

  // Counts per node kind for filter pills
  const kindCounts = useMemo(() => {
    const counts: Record<NodeKind, number> = { service: 0, database: 0, queue: 0, external: 0 };
    for (const n of graph.nodes) {
      counts[normalizeNodeKind(n.kind)] += 1;
    }
    return counts;
  }, [graph.nodes]);

  // Stable team -> color legend mapping (only for assigned teams)
  const { teamColorMap, teamLegend } = useMemo(() => {
    const indexMap = new Map<string, number>();
    const legend: Array<{ id: string; name: string; color: string }> = [];
    const seen = new Set<string>();
    const sorted = [...graph.nodes].sort((a, b) =>
      (a.team_name || a.team_id || "").localeCompare(b.team_name || b.team_id || ""),
    );
    for (const n of sorted) {
      if (normalizeNodeKind(n.kind) !== "service") continue;
      const key = n.team_id || n.team_name;
      if (!key) continue;
      const color = getTeamColor(key, indexMap);
      if (!seen.has(key)) {
        seen.add(key);
        legend.push({ id: key, name: n.team_name || key, color });
      }
    }
    return { teamColorMap: indexMap, teamLegend: legend };
  }, [graph.nodes]);

  const visibleNodes = useMemo(() => {
    if (kindFilter === "all") return graph.nodes;
    return graph.nodes.filter((n) => normalizeNodeKind(n.kind) === kindFilter);
  }, [graph.nodes, kindFilter]);

  const filteredEdges = useMemo(() => {
    const visibleIds = new Set(visibleNodes.map((n) => n.id));
    let edges = graph.edges.filter((e) => visibleIds.has(e.consumer_id) && visibleIds.has(e.producer_id));
    if (edgeFilter === "otlp") {
      edges = edges.filter((e) => e.sources?.includes("otlp") || e.total_calls > 0);
    } else if (edgeFilter === "undeclared") {
      edges = edges.filter((e) => e.undeclared);
    }
    return edges;
  }, [graph.edges, visibleNodes, edgeFilter]);

  useEffect(() => {
    const svgEl = svgRef.current;
    if (!svgEl) return;

    const w = dimensions.width;
    const h = dimensions.height;
    const svg = d3.select(svgEl);
    svg.selectAll("*").remove();

    // ── Defs: architectural grid pattern, vignette, glows, arrow markers ──
    const defs = svg.append("defs");

    // 48px hairline grid + crisp dot intersections
    const gridPattern = defs
      .append("pattern")
      .attr("id", "tessera-grid")
      .attr("width", 48)
      .attr("height", 48)
      .attr("patternUnits", "userSpaceOnUse");

    gridPattern
      .append("path")
      .attr("d", "M 48 0 L 0 0 0 48")
      .attr("fill", "none")
      .attr("stroke", "#18181b")
      .attr("stroke-width", 1);

    gridPattern
      .append("circle")
      .attr("cx", 0)
      .attr("cy", 0)
      .attr("r", 1.1)
      .attr("fill", "#27272a");

    // Radial mask so grid fades softly toward edges
    const gridMaskGrad = defs
      .append("radialGradient")
      .attr("id", "tessera-grid-fade")
      .attr("cx", "50%")
      .attr("cy", "46%")
      .attr("r", "65%");
    gridMaskGrad.append("stop").attr("offset", "0%").attr("stop-color", "#ffffff").attr("stop-opacity", 1);
    gridMaskGrad.append("stop").attr("offset", "72%").attr("stop-color", "#ffffff").attr("stop-opacity", 0.65);
    gridMaskGrad.append("stop").attr("offset", "100%").attr("stop-color", "#ffffff").attr("stop-opacity", 0.08);

    const gridMask = defs.append("mask").attr("id", "tessera-grid-mask");
    gridMask.append("rect").attr("width", w).attr("height", h).attr("fill", "url(#tessera-grid-fade)");

    // Subtle ambient teal radial glow in center background
    const ambientGrad = defs
      .append("radialGradient")
      .attr("id", "tessera-ambient")
      .attr("cx", "50%")
      .attr("cy", "45%")
      .attr("r", "55%");
    ambientGrad.append("stop").attr("offset", "0%").attr("stop-color", "#5eead4").attr("stop-opacity", 0.045);
    ambientGrad.append("stop").attr("offset", "55%").attr("stop-color", "#818cf8").attr("stop-opacity", 0.018);
    ambientGrad.append("stop").attr("offset", "100%").attr("stop-color", "#09090b").attr("stop-opacity", 0);

    // Glow filters
    const softGlow = defs.append("filter").attr("id", "node-soft-glow").attr("x", "-60%").attr("y", "-60%").attr("width", "220%").attr("height", "220%");
    softGlow.append("feGaussianBlur").attr("stdDeviation", "4").attr("result", "blur");
    const softMerge = softGlow.append("feMerge");
    softMerge.append("feMergeNode").attr("in", "blur");
    softMerge.append("feMergeNode").attr("in", "SourceGraphic");

    const breakingGlow = defs.append("filter").attr("id", "breaking-glow").attr("x", "-80%").attr("y", "-80%").attr("width", "260%").attr("height", "260%");
    breakingGlow.append("feGaussianBlur").attr("stdDeviation", "5.5").attr("result", "blur");
    const breakMerge = breakingGlow.append("feMerge");
    breakMerge.append("feMergeNode").attr("in", "blur");
    breakMerge.append("feMergeNode").attr("in", "SourceGraphic");

    // Arrowhead markers
    const addMarker = (id: string, color: string) => {
      defs
        .append("marker")
        .attr("id", id)
        .attr("viewBox", "0 0 10 8")
        .attr("refX", 7.5)
        .attr("refY", 4)
        .attr("markerWidth", 7)
        .attr("markerHeight", 6)
        .attr("orient", "auto")
        .append("path")
        .attr("d", "M 0 0.8 L 8.5 4 L 0 7.2 L 2 4 Z")
        .attr("fill", color);
    };
    addMarker("arrow-verified", "#5eead4");
    addMarker("arrow-undeclared", "#fbbf24");
    addMarker("arrow-declared", "#52525b");
    addMarker("arrow-highlight", "#fafafa");

    // Background layers (non-zooming architectural canvas)
    svg.append("rect").attr("width", w).attr("height", h).attr("fill", "#09090b");
    svg.append("rect").attr("width", w).attr("height", h).attr("fill", "url(#tessera-ambient)");
    svg
      .append("rect")
      .attr("width", w)
      .attr("height", h)
      .attr("fill", "url(#tessera-grid)")
      .attr("mask", "url(#tessera-grid-mask)");

    if (!visibleNodes.length) return;

    // Zoomable viewport group
    const viewport = svg.append("g").attr("class", "tessera-viewport");

    // ── Compute topological Flow (DAG) positions ──
    const layerMap = computeFlowLayers(visibleNodes, filteredEdges);
    const maxLayer = Math.max(0, ...Array.from(layerMap.values()));
    const byLayer = new Map<number, GraphNode[]>();
    for (const n of visibleNodes) {
      const l = layerMap.get(n.id) ?? 0;
      if (!byLayer.has(l)) byLayer.set(l, []);
      byLayer.get(l)!.push(n);
    }
    // Sort within each layer by kind -> team -> call volume for architectural harmony
    const kindOrder: Record<NodeKind, number> = { service: 0, queue: 1, database: 2, external: 3 };
    for (const [, list] of byLayer) {
      list.sort((a, b) => {
        const ko = kindOrder[normalizeNodeKind(a.kind)] - kindOrder[normalizeNodeKind(b.kind)];
        if (ko !== 0) return ko;
        const tc = (a.team_name || "").localeCompare(b.team_name || "");
        if (tc !== 0) return tc;
        return (b.observed_calls || 0) - (a.observed_calls || 0);
      });
    }

    const padX = Math.max(115, w * 0.13);
    const usableW = Math.max(360, w - padX * 2);
    const colGap = maxLayer > 0 ? usableW / maxLayer : 0;

    const simNodes: SimNode[] = visibleNodes.map((n) => {
      const l = layerMap.get(n.id) ?? 0;
      const siblings = byLayer.get(l) ?? [n];
      const idx = siblings.findIndex((s) => s.id === n.id);
      const count = siblings.length;
      const rowSpacing = Math.min(132, Math.max(96, (h - 140) / Math.max(1, count)));
      const totalH = (count - 1) * rowSpacing;
      const baseX = maxLayer === 0 ? w / 2 + (idx - (count - 1) / 2) * 165 : padX + l * colGap;
      const baseY = maxLayer === 0 ? h / 2 : h / 2 - totalH / 2 + idx * rowSpacing;
      return {
        data: n,
        layer: l,
        baseX,
        baseY,
        x: baseX,
        y: baseY,
      };
    });

    const nodeById = new Map(simNodes.map((n) => [n.data.id, n]));
    const pairExists = new Set(filteredEdges.map((e) => `${e.consumer_id}->${e.producer_id}`));

    const simEdges: SimEdge[] = filteredEdges
      .filter((e) => nodeById.has(e.consumer_id) && nodeById.has(e.producer_id))
      .map((e, idx) => ({
        source: nodeById.get(e.consumer_id)!,
        target: nodeById.get(e.producer_id)!,
        data: e,
        hasReverse: pairExists.has(`${e.producer_id}->${e.consumer_id}`),
        edgeIndex: idx,
      }));

    // Create edge-specific gradients for smooth verified links
    for (const edge of simEdges) {
      if (!edge.data.undeclared && (edge.data.sources?.includes("otlp") || edge.data.total_calls > 0)) {
        const grad = defs
          .append("linearGradient")
          .attr("id", `edge-grad-${edge.edgeIndex}`)
          .attr("gradientUnits", "userSpaceOnUse");
        grad.append("stop").attr("offset", "0%").attr("stop-color", "#52525b").attr("stop-opacity", 0.7);
        grad.append("stop").attr("offset", "55%").attr("stop-color", "#5eead4").attr("stop-opacity", 0.65);
        grad.append("stop").attr("offset", "100%").attr("stop-color", "#5eead4").attr("stop-opacity", 0.92);
      }
    }

    // ── Edge Layer ──
    const edgeLayer = viewport.append("g").attr("class", "edges");
    const edgeGroups = edgeLayer
      .selectAll<SVGGElement, SimEdge>("g.edge-group")
      .data(simEdges)
      .join("g")
      .attr("class", "edge-group");

    const strokeWidth = (e: GraphEdge) => {
      if (!e.total_calls || e.total_calls <= 0) return 1.4;
      return Math.min(4.2, Math.max(1.6, 1.1 + Math.log10(e.total_calls + 1) * 0.55));
    };

    const isLiveEdge = (e: GraphEdge) => e.sources?.includes("otlp") || e.total_calls > 0;

    // Base arc path
    const baseArcs = edgeGroups
      .append("path")
      .attr("fill", "none")
      .attr("stroke-linecap", "round")
      .attr("stroke", (d) => {
        if (d.data.undeclared) return "#fbbf24";
        if (isLiveEdge(d.data)) return `url(#edge-grad-${d.edgeIndex})`;
        return "#3f3f46";
      })
      .attr("stroke-width", (d) => strokeWidth(d.data))
      .attr("stroke-dasharray", (d) => (d.data.undeclared ? "6 5" : null))
      .attr("stroke-opacity", (d) => (d.data.undeclared ? 0.85 : isLiveEdge(d.data) ? 0.85 : 0.65))
      .attr("marker-end", (d) =>
        d.data.undeclared
          ? "url(#arrow-undeclared)"
          : isLiveEdge(d.data)
            ? "url(#arrow-verified)"
            : "url(#arrow-declared)",
      );

    // Animated OTLP flow overlay pulse along live edges
    const flowArcs = edgeGroups
      .filter((d) => isLiveEdge(d.data))
      .append("path")
      .attr("fill", "none")
      .attr("stroke-linecap", "round")
      .attr("pointer-events", "none")
      .attr("stroke", (d) => (d.data.undeclared ? "#fde68a" : "#99f6e4"))
      .attr("stroke-width", (d) => Math.max(1.2, strokeWidth(d.data) * 0.55))
      .attr("stroke-dasharray", (d) => (d.data.undeclared ? "4 14" : "5 23"))
      .attr("stroke-opacity", (d) => (d.data.undeclared ? 0.85 : 0.72))
      .attr("class", (d) => (d.data.undeclared ? "edge-flow-undeclared" : "edge-flow-pulse"));

    // Floating midpoint metric pills
    const metricLayer = viewport.append("g").attr("class", "edge-metrics");
    const metricGroups = metricLayer
      .selectAll<SVGGElement, SimEdge>("g.metric-pill")
      .data(simEdges.filter((e) => e.data.total_calls > 0 || e.data.undeclared))
      .join("g")
      .attr("class", "metric-pill")
      .attr("pointer-events", "none")
      .style("opacity", showMetrics ? 0.92 : 0);

    metricGroups.each(function (d) {
      const g = d3.select(this);
      const labelText =
        d.data.total_calls > 0
          ? `${formatCompact(d.data.total_calls)}${d.data.max_latency_p99_ms > 0 ? ` · ${formatLatency(d.data.max_latency_p99_ms)}` : ""}`
          : "undeclared";
      const pillW = Math.max(46, labelText.length * 6.1 + 14);
      g.append("rect")
        .attr("x", -pillW / 2)
        .attr("y", -9.5)
        .attr("width", pillW)
        .attr("height", 19)
        .attr("rx", 9.5)
        .attr("fill", "#09090b")
        .attr("fill-opacity", 0.92)
        .attr("stroke", d.data.undeclared ? "rgba(251, 191, 36, 0.45)" : "#27272a")
        .attr("stroke-width", 1);

      g.append("text")
        .attr("text-anchor", "middle")
        .attr("dy", "0.33em")
        .attr("font-family", "'IBM Plex Mono', monospace")
        .attr("font-size", "9px")
        .attr("font-weight", "500")
        .attr("fill", d.data.undeclared ? "#fbbf24" : "#a1a1aa")
        .text(labelText);
    });

    // ── Node Layer: Sleek layered obsidian SVG service nodes ──
    const nodeLayer = viewport.append("g").attr("class", "nodes");
    const queryLower = highlightQuery.trim().toLowerCase();

    const nodeGroups = nodeLayer
      .selectAll<SVGGElement, SimNode>("g.service-node")
      .data(simNodes)
      .join("g")
      .attr("class", "service-node")
      .style("cursor", "pointer");

    nodeGroups.each(function (d) {
      const g = d3.select(this);
      const n = d.data;
      const kind = normalizeNodeKind(n.kind);
      const accentColor = getNodeColor(n, teamColorMap);
      const isSelected = selectedNodeId === n.id;
      const isMatched =
        queryLower.length > 0 &&
        (n.name.toLowerCase().includes(queryLower) ||
          (n.display_name || "").toLowerCase().includes(queryLower) ||
          (n.team_name || "").toLowerCase().includes(queryLower) ||
          (n.language || "").toLowerCase().includes(queryLower) ||
          kind.includes(queryLower) ||
          (n.inferred_owners ?? []).some((o) => o.toLowerCase().includes(queryLower)));

      // 1. Pulsing crimson halo for pending breaking ChangeSet
      if (n.has_pending_breaking) {
        g.append("circle")
          .attr("r", 30)
          .attr("fill", "rgba(248, 113, 113, 0.08)")
          .attr("stroke", "#f87171")
          .attr("stroke-width", 1.5)
          .attr("filter", "url(#breaking-glow)")
          .attr("class", "breaking-halo");
      }

      if (kind === "database") {
        // ── DATABASE NODE: rich indigo/violet (#818cf8) double-ring + subtle indigo ambient glow + cylinder glyph ──
        g.append("circle")
          .attr("class", "node-ambient-ring")
          .attr("r", isSelected || isMatched ? 28 : 25)
          .attr("fill", "#818cf8")
          .attr("fill-opacity", isSelected || isMatched ? 0.18 : 0.09)
          .attr("stroke", isSelected ? "#5eead4" : "#818cf8")
          .attr("stroke-opacity", isSelected || isMatched ? 0.9 : 0.34)
          .attr("stroke-width", isSelected || isMatched ? 1.6 : 1);

        // Outer indigo ring
        g.append("circle")
          .attr("class", "node-outer-ring")
          .attr("r", 21)
          .attr("fill", "#09090b")
          .attr("stroke", n.has_pending_breaking ? "#f87171" : "#818cf8")
          .attr("stroke-width", 1.85)
          .attr("filter", isSelected || n.has_pending_breaking ? "url(#node-soft-glow)" : null);

        // Second inner double-ring
        g.append("circle")
          .attr("r", 17.4)
          .attr("fill", "#10101a")
          .attr("stroke", "#818cf8")
          .attr("stroke-opacity", 0.45)
          .attr("stroke-width", 1);

        // Crisp database cylinder vector glyph
        const dbG = g.append("g").attr("stroke", "#a5b4fc").attr("stroke-width", 1.35).attr("stroke-linecap", "round").attr("stroke-linejoin", "round");
        dbG
          .append("path")
          .attr("d", "M -6.2,-4.4 L -6.2,4.5 A 6.2,2.2 0 0,0 6.2,4.5 L 6.2,-4.4")
          .attr("fill", "rgba(129, 140, 248, 0.14)");
        dbG
          .append("ellipse")
          .attr("cx", 0)
          .attr("cy", -4.4)
          .attr("rx", 6.2)
          .attr("ry", 2.2)
          .attr("fill", "rgba(129, 140, 248, 0.24)");
        dbG
          .append("path")
          .attr("d", "M -6.2,0.1 A 6.2,2.2 0 0,0 6.2,0.1")
          .attr("fill", "none");
      } else if (kind === "queue") {
        // ── QUEUE NODE: amber (#fbbf24) hexagon silhouette + ambient glow + layered message-stream glyph ──
        g.append("path")
          .attr("class", "node-ambient-ring")
          .attr("d", hexPath(isSelected || isMatched ? 29.5 : 26.5))
          .attr("fill", "#fbbf24")
          .attr("fill-opacity", isSelected || isMatched ? 0.17 : 0.08)
          .attr("stroke", isSelected ? "#5eead4" : "#fbbf24")
          .attr("stroke-opacity", isSelected || isMatched ? 0.9 : 0.34)
          .attr("stroke-width", isSelected || isMatched ? 1.6 : 1);

        g.append("path")
          .attr("class", "node-outer-ring")
          .attr("d", hexPath(22.5))
          .attr("fill", "#09090b")
          .attr("stroke", n.has_pending_breaking ? "#f87171" : "#fbbf24")
          .attr("stroke-width", 1.85)
          .attr("filter", isSelected || n.has_pending_breaking ? "url(#node-soft-glow)" : null);

        g.append("path")
          .attr("d", hexPath(18))
          .attr("fill", "#15120b")
          .attr("stroke", "rgba(251, 191, 36, 0.3)")
          .attr("stroke-width", 1);

        // Layered message-stream chevron glyph
        g.append("path")
          .attr(
            "d",
            "M -6,-3.8 L 3,-3.8 M 1.1,-5.5 L 3.4,-3.8 L 1.1,-2.1 M -4.2,0 L 5.6,0 M 3.7,-1.7 L 6,0 L 3.7,1.7 M -6,3.8 L 3,3.8 M 1.1,2.1 L 3.4,3.8 L 1.1,5.5",
          )
          .attr("fill", "none")
          .attr("stroke", "#fcd34d")
          .attr("stroke-width", 1.35)
          .attr("stroke-linecap", "round")
          .attr("stroke-linejoin", "round");
      } else if (kind === "external") {
        // ── EXTERNAL NODE: rose/pink (#f472b6) dashed boundary ring + subtle pink glow + globe glyph ──
        g.append("circle")
          .attr("class", "node-ambient-ring")
          .attr("r", isSelected || isMatched ? 27.5 : 24.5)
          .attr("fill", "#f472b6")
          .attr("fill-opacity", isSelected || isMatched ? 0.16 : 0.07)
          .attr("stroke", isSelected ? "#5eead4" : "#f472b6")
          .attr("stroke-opacity", isSelected || isMatched ? 0.85 : 0.28)
          .attr("stroke-width", isSelected || isMatched ? 1.5 : 1);

        g.append("circle")
          .attr("class", "node-outer-ring")
          .attr("r", 20.8)
          .attr("fill", "#09090b")
          .attr("stroke", n.has_pending_breaking ? "#f87171" : "#f472b6")
          .attr("stroke-width", 1.8)
          .attr("stroke-dasharray", "4.5 3")
          .attr("filter", isSelected || n.has_pending_breaking ? "url(#node-soft-glow)" : null);

        g.append("circle")
          .attr("r", 16.5)
          .attr("fill", "#150e13")
          .attr("stroke", "rgba(244, 114, 182, 0.3)")
          .attr("stroke-width", 1);

        // Globe / external API vector glyph
        const extG = g.append("g").attr("fill", "none").attr("stroke", "#f9a8d4").attr("stroke-width", 1.25).attr("stroke-linecap", "round");
        extG.append("circle").attr("r", 6.2).attr("fill", "rgba(244, 114, 182, 0.1)");
        extG.append("ellipse").attr("rx", 2.8).attr("ry", 6.2);
        extG.append("path").attr("d", "M -6.2,0 L 6.2,0 M -5.2,-3.1 L 5.2,-3.1 M -5.2,3.1 L 5.2,3.1").attr("stroke-opacity", 0.85);
      } else {
        // ── SERVICE NODE: sleek obsidian circular node with team ring (or crisp #5eead4 when unassigned) ──
        g.append("circle")
          .attr("class", "node-ambient-ring")
          .attr("r", isSelected || isMatched ? 27 : 24)
          .attr("fill", accentColor)
          .attr("fill-opacity", isSelected || isMatched ? 0.16 : 0.075)
          .attr("stroke", isSelected ? "#5eead4" : accentColor)
          .attr("stroke-opacity", isSelected || isMatched ? 0.9 : 0.3)
          .attr("stroke-width", isSelected || isMatched ? 1.6 : 1);

        g.append("circle")
          .attr("class", "node-outer-ring")
          .attr("r", 20.5)
          .attr("fill", "#09090b")
          .attr("stroke", n.has_pending_breaking ? "#f87171" : accentColor)
          .attr("stroke-width", n.tier === "critical" ? 2.2 : 1.75)
          .attr("filter", isSelected || n.has_pending_breaking ? "url(#node-soft-glow)" : null);

        g.append("circle")
          .attr("r", 16.5)
          .attr("fill", "#111113")
          .attr("stroke", "#27272a")
          .attr("stroke-width", 1);

        g.append("path")
          .attr("d", protocolVectorPath(n.protocols || []))
          .attr("fill", "none")
          .attr("stroke", accentColor)
          .attr("stroke-width", 1.45)
          .attr("stroke-linecap", "round")
          .attr("stroke-linejoin", "round");
      }

      // 6. Tier crown dot at top-right if critical service
      if (kind === "service" && n.tier === "critical") {
        g.append("circle")
          .attr("cx", 14.5)
          .attr("cy", -14.5)
          .attr("r", 3.5)
          .attr("fill", "#09090b")
          .attr("stroke", "#fbbf24")
          .attr("stroke-width", 1.4);
      }

      // 7. Breaking status badge dot at top-left
      if (n.has_pending_breaking) {
        g.append("circle")
          .attr("cx", -14.5)
          .attr("cy", -14.5)
          .attr("r", 4)
          .attr("fill", "#f87171")
          .attr("stroke", "#09090b")
          .attr("stroke-width", 1.5);
      }

      // 8. Dark pill-backed node label (NEVER collides illegibly with edges)
      const labelText = n.name;
      const labelW = Math.max(66, labelText.length * 6.4 + 18);
      const labelGroup = g.append("g").attr("transform", "translate(0, 32)");

      labelGroup
        .append("rect")
        .attr("x", -labelW / 2)
        .attr("y", -9.5)
        .attr("width", labelW)
        .attr("height", 19)
        .attr("rx", 5)
        .attr("fill", "#09090b")
        .attr("fill-opacity", 0.94)
        .attr(
          "stroke",
          isSelected
            ? "#5eead4"
            : n.has_pending_breaking
              ? "rgba(248,113,113,0.45)"
              : kind !== "service"
                ? `${accentColor}55`
                : "#27272a",
        )
        .attr("stroke-width", 1);

      labelGroup
        .append("text")
        .attr("text-anchor", "middle")
        .attr("dy", "0.33em")
        .attr("font-family", "'IBM Plex Mono', monospace")
        .attr("font-size", "10.5px")
        .attr("font-weight", isSelected ? "600" : "500")
        .attr("fill", isSelected ? "#5eead4" : "#fafafa")
        .text(labelText);

      // 9. Micro sub-indicator underneath pill (kind/tech tag for infra nodes, protocol dots or language for services)
      const protos = n.protocols && n.protocols.length > 0 ? n.protocols.slice(0, 4) : [];
      if (kind !== "service") {
        const subTag = (n.language || kind).toLowerCase();
        g.append("text")
          .attr("y", 49)
          .attr("text-anchor", "middle")
          .attr("font-family", "'IBM Plex Mono', monospace")
          .attr("font-size", "8.5px")
          .attr("font-weight", "500")
          .attr("letter-spacing", "0.05em")
          .attr("fill", accentColor)
          .attr("fill-opacity", 0.85)
          .text(subTag.toUpperCase());
      } else if (protos.length > 0) {
        const dotGroup = g.append("g").attr("transform", "translate(0, 47)");
        const spacing = 8;
        const startX = -((protos.length - 1) * spacing) / 2;
        protos.forEach((p, i) => {
          dotGroup
            .append("circle")
            .attr("cx", startX + i * spacing)
            .attr("cy", 0)
            .attr("r", 2.3)
            .attr("fill", protocolColor(p));
        });
      } else if (n.language) {
        g.append("text")
          .attr("y", 49)
          .attr("text-anchor", "middle")
          .attr("font-family", "'IBM Plex Mono', monospace")
          .attr("font-size", "8.5px")
          .attr("fill", "#a1a1aa")
          .text(n.language.toLowerCase());
      }
    });

    // Apply initial search dim if query is active
    if (queryLower.length > 0) {
      nodeGroups.attr("opacity", (d) => {
        const n = d.data;
        const match =
          n.name.toLowerCase().includes(queryLower) ||
          (n.display_name || "").toLowerCase().includes(queryLower) ||
          (n.team_name || "").toLowerCase().includes(queryLower) ||
          (n.language || "").toLowerCase().includes(queryLower) ||
          normalizeNodeKind(n.kind).includes(queryLower) ||
          (n.inferred_owners ?? []).some((o) => o.toLowerCase().includes(queryLower));
        return match ? 1 : 0.25;
      });
    }

    // ── Geometry updater (shared between Flow layout, Force ticks, and Dragging) ──
    const updatePositions = () => {
      baseArcs.each(function (d) {
        const sx = d.source.x ?? 0;
        const sy = d.source.y ?? 0;
        const tx = d.target.x ?? 0;
        const ty = d.target.y ?? 0;
        const dist = Math.hypot(tx - sx, ty - sy);
        const curve = d.hasReverse ? Math.max(36, dist * 0.16) : Math.min(34, dist * 0.09);
        const geom = computeEdgeCurve(sx, sy, tx, ty, curve);
        d3.select(this).attr("d", geom.path);

        // Update gradient coordinates
        const grad = defs.select(`#edge-grad-${d.edgeIndex}`);
        if (!grad.empty()) {
          grad.attr("x1", sx).attr("y1", sy).attr("x2", tx).attr("y2", ty);
        }
      });

      flowArcs.attr("d", (d) => {
        const sx = d.source.x ?? 0;
        const sy = d.source.y ?? 0;
        const tx = d.target.x ?? 0;
        const ty = d.target.y ?? 0;
        const dist = Math.hypot(tx - sx, ty - sy);
        const curve = d.hasReverse ? Math.max(36, dist * 0.16) : Math.min(34, dist * 0.09);
        return computeEdgeCurve(sx, sy, tx, ty, curve).path;
      });

      metricGroups.attr("transform", (d) => {
        const sx = d.source.x ?? 0;
        const sy = d.source.y ?? 0;
        const tx = d.target.x ?? 0;
        const ty = d.target.y ?? 0;
        const dist = Math.hypot(tx - sx, ty - sy);
        const curve = d.hasReverse ? Math.max(36, dist * 0.16) : Math.min(34, dist * 0.09);
        const geom = computeEdgeCurve(sx, sy, tx, ty, curve);
        return `translate(${geom.midX.toFixed(1)}, ${geom.midY.toFixed(1)})`;
      });

      nodeGroups.attr("transform", (d) => `translate(${(d.x ?? 0).toFixed(1)}, ${(d.y ?? 0).toFixed(1)})`);
    };

    // ── Hover Spotlight & Glassmorphic Tooltip ──
    nodeGroups
      .on("mouseenter", function (event: MouseEvent, d: SimNode) {
        const rect = containerRef.current?.getBoundingClientRect();
        if (rect) {
          setHoveredNode({
            node: d.data,
            x: event.clientX - rect.left,
            y: event.clientY - rect.top,
          });
        }

        const neighborIds = new Set<string>([d.data.id]);
        for (const e of simEdges) {
          if (e.source.data.id === d.data.id) neighborIds.add(e.target.data.id);
          if (e.target.data.id === d.data.id) neighborIds.add(e.source.data.id);
        }

        nodeGroups
          .transition()
          .duration(150)
          .attr("opacity", (n) => (neighborIds.has(n.data.id) ? 1 : 0.18));

        edgeGroups
          .transition()
          .duration(150)
          .attr("opacity", (e) =>
            e.source.data.id === d.data.id || e.target.data.id === d.data.id ? 1 : 0.12,
          );

        metricGroups
          .transition()
          .duration(150)
          .style("opacity", (e) =>
            e.source.data.id === d.data.id || e.target.data.id === d.data.id ? 1 : 0.08,
          );
      })
      .on("mousemove", (event: MouseEvent, d: SimNode) => {
        const rect = containerRef.current?.getBoundingClientRect();
        if (rect) {
          setHoveredNode({
            node: d.data,
            x: event.clientX - rect.left,
            y: event.clientY - rect.top,
          });
        }
      })
      .on("mouseleave", () => {
        setHoveredNode(null);
        nodeGroups
          .transition()
          .duration(180)
          .attr("opacity", (d) => {
            if (!queryLower) return 1;
            const n = d.data;
            const match =
              n.name.toLowerCase().includes(queryLower) ||
              (n.display_name || "").toLowerCase().includes(queryLower) ||
              (n.team_name || "").toLowerCase().includes(queryLower) ||
              (n.language || "").toLowerCase().includes(queryLower) ||
              normalizeNodeKind(n.kind).includes(queryLower) ||
              (n.inferred_owners ?? []).some((o) => o.toLowerCase().includes(queryLower));
            return match ? 1 : 0.25;
          });
        edgeGroups.transition().duration(180).attr("opacity", 1);
        metricGroups
          .transition()
          .duration(180)
          .style("opacity", showMetrics ? 0.92 : 0);
      })
      .on("click", (event: MouseEvent, d: SimNode) => {
        event.stopPropagation();
        onSelectNode?.(d.data);
      });

    // ── Zoom & Pan + Fit-to-View ──
    const zoom = d3
      .zoom<SVGSVGElement, unknown>()
      .scaleExtent([0.35, 2.6])
      .on("zoom", (event) => {
        viewport.attr("transform", event.transform.toString());
      });

    svg.call(zoom);
    zoomBehaviorRef.current = zoom;

    const fitToView = (animate = true) => {
      if (!simNodes.length) return;
      let minX = Infinity,
        maxX = -Infinity,
        minY = Infinity,
        maxY = -Infinity;
      for (const n of simNodes) {
        const x = n.x ?? 0;
        const y = n.y ?? 0;
        if (x < minX) minX = x;
        if (x > maxX) maxX = x;
        if (y < minY) minY = y;
        if (y > maxY) maxY = y;
      }
      const pad = 92;
      const bw = Math.max(120, maxX - minX + pad * 2);
      const bh = Math.max(120, maxY - minY + pad * 2);
      const scale = Math.min(1.18, Math.max(0.45, Math.min(w / bw, h / bh)));
      const tx = w / 2 - ((minX + maxX) / 2) * scale;
      const ty = h / 2 - ((minY + maxY) / 2) * scale;
      const transform = d3.zoomIdentity.translate(tx, ty).scale(scale);
      if (animate) {
        svg.transition().duration(360).call(zoom.transform, transform);
      } else {
        svg.call(zoom.transform, transform);
      }
    };
    fitViewRef.current = () => fitToView(true);

    // ── Drag Behavior (works cleanly in both Flow and Force modes!) ──
    let simulation: d3.Simulation<SimNode, undefined> | null = null;

    if (layoutMode === "force") {
      simulation = d3
        .forceSimulation(simNodes)
        .force(
          "link",
          d3
            .forceLink<SimNode, SimEdge>(simEdges)
            .id((d) => d.data.id)
            .distance(175)
            .strength(0.55),
        )
        .force("charge", d3.forceManyBody().strength(-520))
        .force("center", d3.forceCenter(w / 2, h / 2))
        .force("x", d3.forceX<SimNode>((d) => d.baseX).strength(0.16))
        .force("y", d3.forceY<SimNode>(h / 2).strength(0.06))
        .force("collision", d3.forceCollide<SimNode>().radius(58))
        .on("tick", updatePositions);

      // Run a brief warm-up so it renders settled immediately
      simulation.tick(45);
      updatePositions();
      fitToView(false);
    } else {
      // Flow (DAG) architectural layout: instant, organized, zero hairball
      updatePositions();
      fitToView(false);
    }

    const drag = d3
      .drag<SVGGElement, SimNode>()
      .on("start", (event, d) => {
        if (simulation && !event.active) simulation.alphaTarget(0.25).restart();
        d.fx = d.x;
        d.fy = d.y;
      })
      .on("drag", (event, d) => {
        d.x = event.x;
        d.y = event.y;
        d.fx = event.x;
        d.fy = event.y;
        if (!simulation) updatePositions();
      })
      .on("end", (event, d) => {
        if (simulation && !event.active) simulation.alphaTarget(0);
        if (layoutMode === "force") {
          d.fx = null;
          d.fy = null;
        }
      });

    nodeGroups.call(drag);

    return () => {
      simulation?.stop();
    };
  }, [visibleNodes, filteredEdges, dimensions, layoutMode, showMetrics, selectedNodeId, highlightQuery, teamColorMap, onSelectNode]);

  const zoomBy = (factor: number) => {
    if (!svgRef.current || !zoomBehaviorRef.current) return;
    d3.select(svgRef.current).transition().duration(200).call(zoomBehaviorRef.current.scaleBy, factor);
  };

  return (
    <div
      ref={containerRef}
      style={{ height }}
      className={cn(
        "relative w-full overflow-hidden rounded-xl border border-line bg-bg select-none",
        className,
      )}
    >
      <svg ref={svgRef} className="h-full w-full" />

      {/* Top-Left: Layout Mode + Kind Filters + Edge Filter Controls */}
      <div className="pointer-events-auto absolute left-3 top-3 z-10 flex max-w-[calc(100%-15rem)] flex-wrap items-center gap-1.5">
        <div className="flex items-center rounded-lg border border-line bg-bg-raised/90 p-0.5 backdrop-blur-md">
          {(["flow", "force"] as const).map((mode) => (
            <button
              key={mode}
              type="button"
              onClick={() => setLayoutMode(mode)}
              className={cn(
                "rounded-md px-2.5 py-1 font-mono text-[10px] font-medium uppercase tracking-wider transition-colors",
                layoutMode === mode
                  ? "bg-accent-dim text-accent"
                  : "text-t3 hover:text-t2",
              )}
            >
              {mode === "flow" ? "Flow (DAG)" : "Force"}
            </button>
          ))}
        </div>

        {/* Kind Filter Pills */}
        <div className="flex items-center rounded-lg border border-line bg-bg-raised/90 p-0.5 backdrop-blur-md">
          {(
            [
              { id: "all", label: "All", count: graph.nodes.length, color: undefined },
              { id: "service", label: "Services", count: kindCounts.service, color: nodeKindColor("service") },
              { id: "database", label: "Databases", count: kindCounts.database, color: nodeKindColor("database") },
              { id: "queue", label: "Queues", count: kindCounts.queue, color: nodeKindColor("queue") },
              { id: "external", label: "External", count: kindCounts.external, color: nodeKindColor("external") },
            ] as const
          ).map((k) => (
            <button
              key={k.id}
              type="button"
              onClick={() => setKindFilter(k.id)}
              className={cn(
                "inline-flex items-center gap-1.5 rounded-md px-2 py-1 font-mono text-[10px] font-medium transition-colors",
                kindFilter === k.id
                  ? "bg-bg-surface text-t1"
                  : "text-t3 hover:text-t2",
              )}
            >
              {k.color && (
                <span
                  className="h-1.5 w-1.5 rounded-full"
                  style={{ backgroundColor: k.color }}
                />
              )}
              <span>{k.label}</span>
              {k.count > 0 && (
                <span className="text-[9px] text-t3">{k.count}</span>
              )}
            </button>
          ))}
        </div>

        <div className="flex items-center rounded-lg border border-line bg-bg-raised/90 p-0.5 backdrop-blur-md">
          {(
            [
              { id: "all", label: "All Edges" },
              { id: "otlp", label: "Live OTLP" },
              { id: "undeclared", label: "Undeclared" },
            ] as const
          ).map((f) => (
            <button
              key={f.id}
              type="button"
              onClick={() => setEdgeFilter(f.id)}
              className={cn(
                "rounded-md px-2 py-1 font-mono text-[10px] font-medium transition-colors",
                edgeFilter === f.id
                  ? f.id === "undeclared"
                    ? "bg-amber-dim text-amber"
                    : "bg-bg-surface text-t1"
                  : "text-t3 hover:text-t2",
              )}
            >
              {f.label}
            </button>
          ))}
        </div>
      </div>

      {/* Top-Right: Edge Labels Toggle + Zoom Controls */}
      <div className="pointer-events-auto absolute right-3 top-3 z-10 flex items-center gap-1.5">
        <button
          type="button"
          onClick={() => setShowMetrics((v) => !v)}
          className={cn(
            "rounded-lg border px-2.5 py-1.5 font-mono text-[10px] font-medium transition-colors backdrop-blur-md",
            showMetrics
              ? "border-accent/30 bg-accent-dim text-accent"
              : "border-line bg-bg-raised/90 text-t3 hover:text-t2",
          )}
        >
          Show Metrics
        </button>

        <div className="flex items-center overflow-hidden rounded-lg border border-line bg-bg-raised/90 backdrop-blur-md">
          <button
            type="button"
            onClick={() => zoomBy(1.25)}
            className="px-2.5 py-1 font-mono text-xs text-t2 transition-colors hover:bg-bg-hover hover:text-t1"
            title="Zoom in"
          >
            +
          </button>
          <button
            type="button"
            onClick={() => zoomBy(0.8)}
            className="border-x border-line px-2.5 py-1 font-mono text-xs text-t2 transition-colors hover:bg-bg-hover hover:text-t1"
            title="Zoom out"
          >
            &minus;
          </button>
          <button
            type="button"
            onClick={() => fitViewRef.current?.()}
            className="flex items-center gap-1 px-2.5 py-1 font-mono text-[10px] text-t2 transition-colors hover:bg-bg-hover hover:text-accent"
            title="Fit graph to view"
          >
            <FitIcon className="h-3 w-3" />
            Fit
          </button>
        </div>
      </div>

      {/* Bottom-Left: Node Kinds + Edge Styles Legend (+ Teams if assigned) */}
      <div className="pointer-events-auto absolute bottom-3 left-3 z-10 flex max-w-[calc(100%-1.5rem)] flex-wrap items-center gap-x-3.5 gap-y-1.5 rounded-lg border border-line bg-bg-raised/90 px-3 py-2 backdrop-blur-md">
        {/* Node Kinds */}
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[10px] text-t2">
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2.5 w-2.5 rounded-full border-[1.5px] border-accent bg-bg" />
            Service
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2.5 w-2.5 rounded-full border-[1.5px] border-[#818cf8] bg-[#818cf8]/20 ring-1 ring-[#818cf8]/40" />
            Database
          </span>
          <span className="inline-flex items-center gap-1.5">
            <svg className="h-2.5 w-2.5 text-amber" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.5">
              <path d="M6 1L10.5 3.5V8.5L6 11L1.5 8.5V3.5Z" />
            </svg>
            Queue
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2.5 w-2.5 rounded-full border border-dashed border-[#f472b6] bg-[#f472b6]/15" />
            External
          </span>
        </div>

        <span className="hidden h-3 w-px bg-line sm:inline-block" />

        {/* Edge Semantics */}
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[10px] text-t3">
          <span className="inline-flex items-center gap-1.5">
            <span className="h-0.5 w-3.5 rounded-full bg-accent" />
            Verified / Live OTLP
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="h-0.5 w-3.5 border-t border-dashed border-amber" />
            Undeclared
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="h-0.5 w-3.5 rounded-full bg-line-strong" />
            Declared
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2 w-2 rounded-full bg-red ring-2 ring-red/30" />
            Breaking
          </span>
        </div>

        {teamLegend.length > 0 && (
          <>
            <span className="hidden h-3 w-px bg-line lg:inline-block" />
            <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
              {teamLegend.slice(0, 5).map((t) => (
                <span key={t.id} className="inline-flex items-center gap-1 text-[10.5px] text-t3">
                  <span className="h-1.5 w-1.5 rounded-full" style={{ backgroundColor: t.color }} />
                  {t.name}
                </span>
              ))}
            </div>
          </>
        )}
      </div>

      {/* Empty state if 0 total nodes */}
      {graph.nodes.length === 0 && (
        emptyState ? (
          <div className="pointer-events-auto absolute inset-0 z-10 flex justify-center overflow-y-auto p-2 sm:p-6 [&>*]:my-auto">
            {emptyState}
          </div>
        ) : (
          <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center text-center">
            <p className="text-sm font-medium text-t2">No services in topology</p>
            <p className="mt-1 text-xs text-t3">
              Plug in a repo, Docker, Kubernetes, or OTLP traffic to populate the map.
            </p>
          </div>
        )
      )}

      {/* Filtered empty state (nodes exist, but none match kindFilter) */}
      {graph.nodes.length > 0 && visibleNodes.length === 0 && (
        <div className="pointer-events-auto absolute inset-0 z-10 flex flex-col items-center justify-center text-center">
          <p className="text-xs font-medium text-t2">
            No {nodeKindLabel(kindFilter).toLowerCase()} nodes in this view
          </p>
          <button
            type="button"
            onClick={() => setKindFilter("all")}
            className="mt-2 rounded-md border border-line-strong bg-bg-raised px-3 py-1 font-mono text-[11px] text-accent hover:bg-bg-hover"
          >
            Show all ({graph.nodes.length})
          </button>
        </div>
      )}

      {/* Glassmorphic Hover Tooltip Card */}
      {hoveredNode && (
        <div
          className="topology-tooltip pointer-events-none absolute z-30 w-72 rounded-lg p-3 transition-opacity"
          style={{
            left: Math.min(dimensions.width - 296, Math.max(12, hoveredNode.x + 18)),
            top: Math.min(dimensions.height - 215, Math.max(12, hoveredNode.y - 18)),
          }}
        >
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0">
              <p className="truncate font-mono text-xs font-semibold text-t1">
                {hoveredNode.node.name}
              </p>
              <div className="mt-1 flex flex-wrap items-center gap-1.5">
                <NodeKindBadge kind={hoveredNode.node.kind} />
                {hoveredNode.node.language && (
                  <LanguageBadge language={hoveredNode.node.language} />
                )}
              </div>
            </div>
            {normalizeNodeKind(hoveredNode.node.kind) === "service" && (
              <span className="shrink-0 rounded border border-line-strong bg-bg-surface px-1.5 py-0.5 font-mono text-[9px] uppercase text-t2">
                {hoveredNode.node.tier}
              </span>
            )}
          </div>

          {/* Team or Inferred Contributors */}
          <div className="mt-2 flex items-center gap-1.5 text-[11px]">
            <span
              className="h-2 w-2 shrink-0 rounded-full"
              style={{ backgroundColor: getNodeColor(hoveredNode.node, teamColorMap) }}
            />
            {hoveredNode.node.team_name ? (
              <span className="truncate text-t2">
                Team: <span className="text-t1">{hoveredNode.node.team_name}</span>
              </span>
            ) : (hoveredNode.node.inferred_owners?.length ?? 0) > 0 ? (
              <span className="truncate text-t2">
                Maintainers:{" "}
                <span className="font-mono text-[10.5px] text-accent">
                  {hoveredNode.node.inferred_owners!.slice(0, 3).join(", ")}
                </span>
              </span>
            ) : (
              <span className="text-t3">
                {normalizeNodeKind(hoveredNode.node.kind) === "service"
                  ? "No team assigned"
                  : `${nodeKindLabel(hoveredNode.node.kind)} dependency`}
              </span>
            )}
          </div>

          {hoveredNode.node.protocols?.length > 0 && (
            <div className="mt-2 flex flex-wrap gap-1">
              {hoveredNode.node.protocols.map((p) => (
                <span
                  key={p}
                  className="rounded px-1.5 py-0.5 font-mono text-[9px] uppercase"
                  style={{
                    backgroundColor: `${protocolColor(p)}18`,
                    color: protocolColor(p),
                  }}
                >
                  {protocolLabel(p)}
                </span>
              ))}
            </div>
          )}

          <div className="mt-2.5 grid grid-cols-4 gap-1.5 border-t border-line/80 pt-2 font-mono">
            <div>
              <p className="text-[8.5px] uppercase text-t3">Exposes</p>
              <p className="text-[11px] font-medium text-t1">
                {hoveredNode.node.operation_count} ops
              </p>
            </div>
            <div>
              <p className="text-[8.5px] uppercase text-t3">Needs</p>
              <p className="text-[11px] font-medium text-accent">
                {hoveredNode.node.needs_count ?? 0}
              </p>
            </div>
            <div>
              <p className="text-[8.5px] uppercase text-t3">Calls</p>
              <p className="text-[11px] font-medium text-t1">
                {formatCompact(hoveredNode.node.observed_calls)}
              </p>
            </div>
            <div>
              <p className="text-[8.5px] uppercase text-t3">Errors</p>
              <p
                className={cn(
                  "text-[11px] font-medium",
                  hoveredNode.node.observed_errors > 0 ? "text-amber" : "text-green",
                )}
              >
                {formatErrorRate(hoveredNode.node.observed_errors, hoveredNode.node.observed_calls)}
              </p>
            </div>
          </div>

          {hoveredNode.node.has_pending_breaking && (
            <div className="mt-2 flex items-center gap-1.5 rounded border border-red/30 bg-red-dim px-2 py-1 font-mono text-[10px] text-red">
              <span className="h-1.5 w-1.5 rounded-full bg-red animate-pulse" />
              Pending breaking ChangeSet
            </div>
          )}
        </div>
      )}
    </div>
  );
}
