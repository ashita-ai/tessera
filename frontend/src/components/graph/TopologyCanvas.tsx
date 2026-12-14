import { useId, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type Ref } from "react";
import { select, zoom, zoomIdentity, zoomTransform, type ZoomBehavior } from "d3";
import type { GraphEdge, GraphNode } from "@/lib/api";
import { formatCompact, formatLatency, getNodeColor, nodeKindLabel, normalizeNodeKind } from "@/lib/utils";
import { DatabaseIcon, GlobeIcon, QueueIcon, ServiceIcon } from "@/components/shared/Icons";
import { directNeighbors, edgePath, fitBoxes, isObserved, keyboardTarget, type layoutGraph, type NodeBox, type Point } from "./topologyLayout";

export const nodeIcons = { service: ServiceIcon, database: DatabaseIcon, queue: QueueIcon, external: GlobeIcon };
export interface CanvasControls {
  zoomBy: (factor: number) => void;
  fit: () => void;
  reveal: (id: string) => void;
}

interface Props {
  width: number;
  layout: ReturnType<typeof layoutGraph>;
  edges: GraphEdge[];
  selectedId?: string;
  matches?: Set<string>;
  force: boolean;
  metrics: boolean;
  onSelect: (node?: GraphNode) => void;
  controls: Ref<CanvasControls>;
}

function transformFor(boxes: NodeBox[], width: number, height: number) {
  const { x, y, k } = fitBoxes(boxes, width, height);
  return zoomIdentity.translate(x, y).scale(k);
}

// Static labels get priority over optional traffic metrics. Suppress a
// metric if it would cover a card or an earlier metric.
function metricLabels(edges: GraphEdge[], positions: Map<string, NodeBox>) {
  const occupied = [...positions.values()].map(({ x, y, width, height }) => ({ x, y, width, height }));
  return edges.map((edge) => {
    if (!isObserved(edge)) return null;
    const source = positions.get(edge.consumer_id)!;
    const target = positions.get(edge.producer_id)!;
    const x = (source.x + target.x) / 2;
    const y = (source.y + target.y) / 2;
    const text = formatCompact(edge.total_calls);
    const width = text.length * 7 + 12;
    const height = 18;
    if (occupied.some((b) => Math.abs(x - b.x) < (b.width + width) / 2 + 2 &&
                            Math.abs(y - b.y) < (b.height + height) / 2 + 2)) return null;
    occupied.push({ x, y, width, height });
    return { x, y, width, text };
  });
}

export function TopologyCanvas({ layout, width, edges, controls, selectedId, matches, force, metrics, onSelect }: Props) {
  const svg = useRef<SVGSVGElement>(null);
  const viewport = useRef<SVGGElement>(null);
  const behavior = useRef<ZoomBehavior<SVGSVGElement, unknown> | null>(null);
  const drag = useRef<(Point & { id: string; moved: boolean }) | null>(null);
  const [offsets, setOffsets] = useState<Map<string, Point>>(new Map());
  const [hoverId, setHoverId] = useState<string>();
  const [tabStop, setTabStop] = useState<string>();
  const marker = useId();
  const { boxes, gap, pitchY, height } = layout;
  const placed = boxes.map((box) => ({ ...box, ...offsets.get(box.node.id) }));
  const positions = new Map(placed.map((box) => [box.node.id, box]));
  const active = hoverId || (selectedId && (!matches || matches.has(selectedId)) ? selectedId : undefined);
  const entryId = tabStop && positions.has(tabStop) ? tabStop : selectedId ?? boxes[0]?.node.id;
  const neighborhood = active && directNeighbors(active, edges);
  const labels = metrics ? metricLabels(edges, positions) : [];

  // Fresh traffic counts replace the node objects but leave the map bounds
  // unchanged. Preserve the user's zoom and pan across those refreshes.
  const { x, y, k } = useMemo(() => fitBoxes(boxes, width, height), [boxes, width, height]);
  useLayoutEffect(() => {
    const root = svg.current!;
    const group = viewport.current!;
    const fit = zoomIdentity.translate(x, y).scale(k);
    const panZoom = zoom<SVGSVGElement, unknown>()
      .scaleExtent([Math.min(0.25, fit.k), 4])
      .filter((event) => {
        if (event.type === "wheel") return event.ctrlKey || event.metaKey;
        return !event.button && !event.target.closest(".service-node");
      })
      .on("zoom", (event) => {
        group.setAttribute("transform", event.transform.toString());
        // Tall maps must still let touch users scroll the page to reach Fit.
        root.style.touchAction = event.transform.k > fit.k && height < window.innerHeight * 0.8 ? "none" : "pan-y";
      });
    behavior.current = panZoom;
    select(root).call(panZoom).call(panZoom.transform, fit);
    return () => {
      select(root).on(".zoom", null).interrupt();
      behavior.current = null;
    };
  }, [x, y, k, height]);

  // A search jump or keyboard move can target a card outside both the
  // zoomed SVG and the visible part of a tall, scrolling mobile page.
  const reveal = (id: string) => {
    const root = svg.current;
    const box = positions.get(id);
    const zoomer = behavior.current;
    if (!root || !box || !zoomer) return;
    const view = zoomTransform(root);
    const [left, top] = view.apply([box.x - box.width / 2, box.y - box.height / 2]);
    const right = left + box.width * view.k;
    const bottom = top + box.height * view.k;
    const k = Math.min((width - 24) / box.width, view.k < 0.8 ? 1 : view.k);
    const visibleHeight = Math.min(height, Math.max(160, window.innerHeight - root.getBoundingClientRect().top - 12));
    if (left < 0 || top < 0 || right > width || bottom > visibleHeight || view.k !== k) {
      const next = zoomIdentity.translate(width / 2 - box.x * k, visibleHeight / 2 - box.y * k).scale(k);
      select(root).call(zoomer.transform, next);
    }
    setTabStop(id);
  };

  useImperativeHandle(controls, () => ({
    reveal: (id) => {
      setHoverId(undefined);
      reveal(id);
    },
    zoomBy: (factor) => {
      if (svg.current && behavior.current) select(svg.current).call(behavior.current.scaleBy, factor);
    },
    fit: () => {
      if (!svg.current || !behavior.current) return;
      select(svg.current).call(behavior.current.transform, transformFor(placed, width, height));
    },
  }));

  const localPoint = (x: number, y: number) =>
    new DOMPoint(x, y).matrixTransform(viewport.current!.getScreenCTM()!.inverse());

  return (
    <svg
      ref={svg}
      role="group"
      aria-label="Dependency map. Use arrow keys to move between nodes and Enter to select one."
      className="block w-full cursor-grab active:cursor-grabbing"
      style={{
        height,
        backgroundImage: "radial-gradient(#27272a 1px, transparent 1px), radial-gradient(ellipse, #0d181a, #09090b 80%)",
        backgroundSize: "20px 20px, 100% 100%",
      }}
      onClick={() => onSelect()}
    >
      <defs>
        {["#71717a", "#5eead4", "#fbbf24"].map((color, index) => (
          <marker key={color} id={marker + index} viewBox="0 0 8 8" refX={7} refY={4}
            markerUnits="userSpaceOnUse" markerWidth={8} markerHeight={8} orient="auto">
            <path d="M0,0L8,4L0,8L2,4Z" fill={color} />
          </marker>
        ))}
      </defs>
      <g ref={viewport} className="tessera-viewport">
        {edges.map((edge, index) => {
          const { consumer_id: from, producer_id: to } = edge;
          const source = positions.get(from)!;
          const target = positions.get(to)!;
          const relevant = active === from || active === to;
          const observed = isObserved(edge);
          const style = edge.undeclared ? 2 : observed || relevant ? 1 : 0;
          const label = labels[index];
          const adjacent = Math.abs(source.x - target.x) <= source.width + gap + 1 &&
            Math.abs(source.y - target.y) <= pitchY + 1;
          const straight = (force && adjacent) || offsets.has(from) || offsets.has(to);
          return (
            <g key={from + ":" + to} opacity={active && !relevant ? 0.14 : 1}>
              <path
                d={edgePath(source, target, gap, pitchY, straight)}
                stroke={style === 2 ? "#fbbf24" : style === 1 ? "#5eead4" : "#71717a"}
                strokeWidth={relevant ? 2 : 1.4}
                strokeOpacity={relevant ? 1 : 0.74}
                fill="none"
                className={observed ? "edge-flow-pulse" : undefined}
                strokeDasharray={observed || edge.undeclared ? "5 4" : undefined}
                markerEnd={`url(#${marker}${style})`}
              >
                <title>
                  {source.node.name} → {target.node.name}
                  {observed ? ` · ${formatCompact(edge.total_calls)} calls · p99 ${formatLatency(edge.max_latency_p99_ms)}` : ""}
                </title>
              </path>
              {label && (
                <g transform={`translate(${label.x},${label.y})`}>
                  <rect x={-label.width / 2} y={-9} width={label.width} height={18} rx={5} fill="#111113" stroke="#3f3f46" />
                  <text y={4} fontSize={11} textAnchor="middle" fill="#e4e4e7">{label.text}</text>
                </g>
              )}
            </g>
          );
        })}
        {placed.map(({ node, x, y, width: w, height: h, lines }) => {
          const kind = normalizeNodeKind(node.kind);
          const Icon = nodeIcons[kind];
          const color = getNodeColor(node);
          const isActive = node.id === active;
          const selected = selectedId === node.id;
          const highlighted = matches?.has(node.id);
          const status = node.has_pending_breaking ? "Review pending" : node.has_drift ? "Drift detected" : "";
          return (
            <g
              key={node.id}
              className="service-node cursor-pointer focus-visible:outline-accent"
              role="button"
              aria-label={`${node.name}, ${nodeKindLabel(kind)}${status ? ", " + status : ""}`}
              aria-pressed={selected}
              tabIndex={entryId === node.id ? 0 : -1}
              transform={`translate(${x - w / 2},${y - h / 2})`}
              opacity={!highlighted && ((neighborhood && !neighborhood.has(node.id)) || (!active && matches)) ? 0.4 : 1}
              onPointerEnter={(event) => { if (event.pointerType === "mouse") setHoverId(node.id); }}
              onPointerLeave={() => setHoverId(undefined)}
              onFocus={(event) => {
                if (!event.currentTarget.matches(":focus-visible")) return;
                setHoverId(node.id);
                reveal(node.id);
              }}
              onBlur={() => setHoverId(undefined)}
              onKeyDown={(event) => {
                if (event.key === "Enter" || event.key === " ") {
                  event.preventDefault();
                  onSelect(node);
                } else if (event.key.startsWith("Arrow")) {
                  event.preventDefault();
                  const index = keyboardTarget(placed, { x, y }, event.key);
                  const next = svg.current?.querySelectorAll<SVGGElement>(".service-node")[index];
                  next?.focus({ preventScroll: true });
                  next?.scrollIntoView({ block: "nearest", inline: "nearest" });
                }
              }}
              onPointerDown={(event) => {
                if (event.button || event.pointerType === "touch") return;
                const start = localPoint(event.clientX, event.clientY);
                drag.current = { id: node.id, x: start.x - x, y: start.y - y, moved: false };
                event.currentTarget.setPointerCapture(event.pointerId);
              }}
              onPointerMove={(event) => {
                const start = drag.current;
                if (!event.buttons || start?.id !== node.id) return;
                const point = localPoint(event.clientX, event.clientY);
                const next = { x: point.x - start.x, y: point.y - start.y };
                if (!start.moved && Math.hypot(next.x - x, next.y - y) < 4) return;
                start.moved = true;
                setOffsets((prev) => new Map(prev).set(node.id, next));
              }}
              onPointerCancel={() => { drag.current = null; }}
              onClick={(event) => {
                event.stopPropagation();
                if (!drag.current?.moved) onSelect(node);
                drag.current = null;
              }}
            >
              <title>{[node.name, node.team_name, node.language, status].filter(Boolean).join(" · ")}</title>
              <rect width={w} height={h} rx={8}
                fill={isActive || selected ? "#123037" : "#14161a"}
                stroke={isActive || selected || highlighted ? "#5eead4" : node.has_pending_breaking ? "#f87171" : color + "85"}
                strokeWidth={isActive || selected || highlighted ? 2 : 1} />
              <svg x={9} y={h / 2 - 8} width={16} height={16} style={{ color }}>
                <Icon className="h-4 w-4" />
              </svg>
              {lines.map((line, i) => (
                <text key={i} x={31} y={h / 2 + (i - (lines.length - 1) / 2) * 15 + 4}
                  fontSize={12} className="font-mono font-medium" fill="#fafafa"
                  textLength={Math.min(w - 37, Array.from(line).length * 7.25)} lengthAdjust="spacingAndGlyphs">
                  {line}
                </text>
              ))}
              {status && <circle cx={w - 3} cy={3} r={4} fill={node.has_pending_breaking ? "#f87171" : "#fbbf24"} stroke="#09090b" />}
            </g>
          );
        })}
      </g>
    </svg>
  );
}
