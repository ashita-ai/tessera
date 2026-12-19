import { forceCollide, forceLink, forceManyBody, forceSimulation, forceX, forceY } from "d3-force";
import type { GraphEdge, GraphNode, ServiceGraph } from "@/lib/api";

export type LayoutMode = "flow" | "force";
export type Point = { x: number; y: number };
export type NodeBox = Point & {
  node: GraphNode;
  width: number;
  height: number;
  lines: string[];
};

export function matchesNode(node: GraphNode, term: string, includeEnvironment = true) {
  const query = term.trim().toLowerCase();
  return [
    node.name, node.display_name, node.team_name, node.language, node.kind, includeEnvironment ? node.environment : undefined,
    ...(node.service_aliases ?? []), ...(node.inferred_owners ?? []), ...(node.protocols ?? []), ...(node.tags ?? []),
  ].some((value) => value?.toLowerCase().includes(query));
}

// A wildcard link has no operation evidence.
function matchesOperation(key: string, query: string) {
  return key && key !== "*" && key.toLowerCase().includes(query);
}

// A single link can carry the same operation from several sources or interfaces.
// Count each operation once per direction and peer in the inspector.
export function operationPreview(edges: GraphEdge[], selectedId: string, term: string) {
  const search = term.trim();
  if (!search) return;
  const query = search.toLowerCase();
  const links: { caller: string; provider: string; operation: string }[] = [];
  let staticKey: string | undefined;
  for (const edge of edges) {
    if (edge.consumer_id !== selectedId && edge.producer_id !== selectedId) continue;
    const seen = new Set<string>();
    for (const { operation_key: key, source } of edge.operations ?? []) {
      if (source === "static" && key?.toLowerCase() === query && key.length <= 200 && !/[?#]/.test(key)) {
        staticKey = key;
      }
      if (seen.has(key) || !matchesOperation(key, query)) continue;
      seen.add(key);
      links.push({ caller: edge.consumer_name, provider: edge.producer_name, operation: key });
    }
  }
  if (!links.length) return;
  // Share exact source operations. Keep free text and observed request
  // paths out of URLs and referrers, including partial searches.
  const path = `/services/${encodeURIComponent(selectedId)}?tab=dependencies`;
  return {
    links,
    to: staticKey ? path + "&operation=" + encodeURIComponent(staticKey) : path,
    state: staticKey ? undefined : { relationshipQuery: search },
  };
}

// Search only the current view. A known operation identifies both endpoints.
export function matchingNodes(nodes: GraphNode[], edges: GraphEdge[], term: string, includeEnvironment = true) {
  const query = term.trim().toLowerCase();
  if (!query) return [];
  const related = new Set<string>();
  for (const edge of edges) {
    if (edge.operations?.some(({ operation_key: key }) => matchesOperation(key, query))) {
      related.add(edge.consumer_id);
      related.add(edge.producer_id);
    }
  }
  const rank = (node: GraphNode) => {
    const name = node.name.toLowerCase();
    return name === query ? 0 : name.startsWith(query) ? 1 : name.includes(query) ? 2 : 3;
  };
  return nodes.filter((node) => related.has(node.id) || matchesNode(node, query, includeEnvironment))
    .sort((a, b) => rank(a) - rank(b));
}

export function filterLinks(graph: ServiceGraph, source: string): ServiceGraph {
  if (source === "all") return graph;
  const edges = graph.edges.filter((edge) => {
    if (source === "connected" || source === "isolated") return true;
    if (source === "undeclared") return edge.undeclared;
    return source === "otlp" ? isObserved(edge) : edge.sources?.includes(source);
  }).map((edge) => {
    // Sources are aggregated by pair. Search only evidence in the selected
    // category. Traffic counters still describe the whole connection.
    if (!edge.operations?.length || source === "connected" || source === "isolated") return edge;
    const evidence = source === "undeclared" ? "otlp" : source;
    const operations = edge.operations.filter((op) => op.source === evidence);
    // Older servers only marked the caller/provider pair. Once an operation
    // has coverage metadata, never include a covered sibling in that search.
    if (source === "undeclared" && operations.some((op) => op.undeclared !== undefined)) {
      return { ...edge, operations: operations.filter((op) => op.undeclared) };
    }
    return { ...edge, operations };
  });
  const connected = new Set(edges.flatMap((edge) => [edge.consumer_id, edge.producer_id]));
  const isolated = source === "isolated";
  return { nodes: graph.nodes.filter((node) => connected.has(node.id) !== isolated), edges: isolated ? [] : edges };
}

const arrows: Record<string, Point> = {
  ArrowDown: { x: 0, y: 1 }, ArrowUp: { x: 0, y: -1 },
  ArrowRight: { x: 1, y: 0 }, ArrowLeft: { x: -1, y: 0 },
};

// Prefer a straight step, then a nearby diagonal at the end of a short row.
export function keyboardTarget(boxes: NodeBox[], origin: Point, key: string) {
  const direction = arrows[key];
  if (!direction) return -1;
  let nearest = -1;
  let score = Infinity;
  boxes.forEach(({ x, y }, index) => {
    const dx = x - origin.x;
    const dy = y - origin.y;
    const forward = dx * direction.x + dy * direction.y;
    if (forward <= 0) return;
    const sideways = Math.abs(dx * direction.y - dy * direction.x);
    if (forward + 2 * sideways < score) {
      nearest = index;
      score = forward + 2 * sideways;
    }
  });
  return nearest;
}

export function isObserved(edge: GraphEdge) {
  return edge.sources?.includes("otlp") || edge.total_calls > 0;
}

export function topologySource(nodes: GraphNode[], edges: GraphEdge[], scanLabel = "Code scan") {
  const traffic = nodes.some((node) => node.observed_calls > 0) || edges.some(isObserved);
  const scanned = edges.some((edge) => edge.sources?.includes("static"));
  const declared = edges.some((edge) => edge.sources?.includes("declared"));
  const sources = [scanned && scanLabel, declared && "Declared dependencies", traffic && "OTLP traffic"];
  return sources.filter(Boolean).join(" · ") || (edges.length ? "Mapped dependencies" : "No mapped dependencies");
}

export function directNeighbors(id: string, edges: GraphEdge[]) {
  const ids = new Set([id]);
  for (const edge of edges) {
    if (edge.consumer_id === id) ids.add(edge.producer_id);
    if (edge.producer_id === id) ids.add(edge.consumer_id);
  }
  return ids;
}

// Break cycles at the remaining node with fewest unplaced callers. Each node
// is processed once, even for reciprocal calls and disconnected components.
function flowRanks(nodes: GraphNode[], edges: GraphEdge[]) {
  const incoming = new Map(nodes.map((node) => [node.id, 0]));
  const outgoing = new Map(nodes.map((node) => [node.id, [] as string[]]));
  for (const { consumer_id: from, producer_id: to } of edges) {
    if (from === to || !incoming.has(from) || !incoming.has(to)) continue;
    outgoing.get(from)!.push(to);
    incoming.set(to, incoming.get(to)! + 1);
  }
  const ranks = new Map<string, number>();
  const ready = [...incoming.keys()].filter((id) => !incoming.get(id));
  while (incoming.size) {
    if (!ready.length) {
      let candidate = "";
      let min = Infinity;
      for (const [id, count] of incoming) {
        if (count < min) {
          candidate = id;
          min = count;
        }
      }
      ready.push(candidate);
    }
    const id = ready.pop()!;
    incoming.delete(id);
    const rank = ranks.get(id) ?? 0;
    ranks.set(id, rank);
    for (const to of outgoing.get(id)!) {
      if (!incoming.has(to)) continue;
      ranks.set(to, Math.max(ranks.get(to) ?? 0, rank + 1));
      const remaining = incoming.get(to)! - 1;
      incoming.set(to, remaining);
      if (!remaining) ready.push(to);
    }
  }
  const depth = Math.max(0, ...ranks.values());
  for (const [id, targets] of outgoing) {
    if (!targets.length && ranks.get(id)) ranks.set(id, depth);
  }
  return { ranks, depth };
}

// Prefer separators over breaking a word. Extremely long names retain the
// distinguishing suffix; the full name remains in the title and inspector.
export function wrapNodeName(name: string, capacity: number): string[] {
  const chars = Array.from(name);
  const lines: string[] = [];
  while (chars.length > capacity && lines.length < 2) {
    const rows = Math.min(3 - lines.length, Math.ceil(chars.length / capacity));
    // Balance the remaining rows, but never lose a suffix that would fit
    // by using more of the current row. Prefer a nearby word boundary.
    const min = Math.min(capacity, Math.max(1, chars.length - capacity * (rows - 1)));
    const target = Math.min(capacity, Math.ceil(chars.length / rows));
    let end = target;
    let distance = Math.floor(capacity / 3);
    for (let i = min; i <= Math.min(capacity, chars.length - 3); i++) {
      if (Math.abs(i - target) <= distance && /[-:/._ ]/.test(chars[i - 1])) {
        end = i;
        distance = Math.abs(i - target);
      }
    }
    lines.push(chars.splice(0, end).join(""));
  }
  lines.push(chars.length > capacity ? "…" + chars.slice(1 - capacity).join("") : chars.join(""));
  return lines;
}

function flowPositions(boxes: NodeBox[], edges: GraphEdge[], cols: number, availableRows: number) {
  const neighbors = new Map(boxes.map(({ node }) => [node.id, [] as string[]]));
  for (const { consumer_id, producer_id } of edges) {
    neighbors.get(consumer_id)?.push(producer_id);
    neighbors.get(producer_id)?.push(consumer_id);
  }
  const { ranks, depth } = flowRanks(boxes.map((box) => box.node), edges);
  const connected = boxes.filter((box) => neighbors.get(box.node.id)!.length);
  const isolated = boxes.filter((box) => !neighbors.get(box.node.id)!.length);
  const isolatedRows = Math.ceil(isolated.length / cols);
  const maxRows = Math.max(Math.ceil(connected.length / cols), availableRows - isolatedRows);
  const columns: NodeBox[][] = Array.from({ length: cols }, () => []);

  // Put the busiest junctions in their preferred columns before spilling
  // smaller branches into nearby space. Never compress an oversized layer.
  const degree = (box: NodeBox) => neighbors.get(box.node.id)!.length;
  connected.sort((a, b) => degree(b) - degree(a));
  for (const box of connected) {
    const ideal = (ranks.get(box.node.id) ?? 0) * (cols - 1) / (depth || 1);
    let best = 0;
    let distance = Infinity;
    columns.forEach((column, i) => {
      if (column.length >= maxRows) return;
      const cost = Math.abs(ideal - i) + 0.5 * column.length / maxRows;
      if (cost < distance) {
        distance = cost;
        best = i;
      }
    });
    columns[best].push(box);
  }

  // Align linked services by the mean position of their neighbors.
  const rows = Math.max(0, ...columns.map((column) => column.length));
  const row = new Map<string, number>();
  for (let pass = 0; pass < 4; pass++) {
    const order = pass % 2 ? [...columns].reverse() : columns;
    for (const column of order) {
      const center = (box: NodeBox) => {
        const ids = neighbors.get(box.node.id)!;
        return ids.reduce((sum, id) => sum + (row.get(id) ?? rows / 2), 0) / ids.length;
      };
      column.sort((a, b) => center(a) - center(b));
      column.forEach((box, i) => row.set(box.node.id, i + Math.floor((rows - column.length) / 2)));
    }
  }
  columns.forEach((column, x) => {
    for (const box of column) {
      box.x = x;
      box.y = row.get(box.node.id)!;
    }
  });
  isolated.forEach((box, i) => {
    box.x = i % cols;
    box.y = rows + Math.floor(i / cols);
  });
}

// A force simulation finds nearby collaborators, including cycles that don't
// have a natural hierarchy. Pack its horizontal bands into non-overlapping
// card slots. Without this pass a distant outlier shrinks every label on Fit.
function forcePositions(boxes: NodeBox[], edges: GraphEdge[], cols: number) {
  const points = boxes.map((box, i) => ({
    box, x: Math.cos(i * 2.4) * Math.sqrt(i), y: Math.sin(i * 2.4) * Math.sqrt(i),
  }));
  const links = edges.map((edge) => ({ source: edge.consumer_id, target: edge.producer_id }));
  const rows = Math.ceil(points.length / cols);
  forceSimulation(points)
    .stop()
    .force("links", forceLink<typeof points[number], typeof links[number]>(links)
      .id((node) => node.box.node.id).distance(1.6).strength(0.5))
    .force("x", forceX().strength(0.15 * rows / cols))
    .force("y", forceY().strength(0.15 * cols / Math.max(1, rows)))
    .force("charge", forceManyBody().strength(-0.15))
    .force("collision", forceCollide(0.55))
    .tick(65);

  points.sort((a, b) => a.y - b.y);
  for (let row = 0; row < rows; row++) {
    const band = points.slice(row * cols, (row + 1) * cols).sort((a, b) => a.x - b.x);
    band.forEach(({ box }, i) => {
      box.x = i + Math.floor((cols - band.length) / 2);
      box.y = row;
    });
  }
}

export function layoutGraph(nodes: GraphNode[], edges: GraphEdge[], width: number, height: number, mode: LayoutMode) {
  const minGap = width < 500 ? 32 : 52;
  const capacity = Math.max(2, Math.floor((width - 24 + minGap) / (138 + minGap)));
  const preferred = Math.ceil(Math.sqrt(nodes.length * width / (height * 3)));
  const cols = Math.max(1, Math.min(nodes.length, capacity, Math.max(nodes.length > 5 ? 3 : 2, preferred)));
  const available = (width - 24 - minGap * (cols - 1)) / cols;
  const cardWidth = Math.max(136, Math.min(206, Math.floor(available)));
  const charCount = Math.floor((cardWidth - 48) / 7.8);
  const boxes = nodes.map((node) => {
    const lines = wrapNodeName(node.name, charCount);
    return { node, x: 0, y: 0, width: cardWidth, height: Math.max(48, lines.length * 16 + 12), lines };
  });
  const cardHeight = Math.max(48, ...boxes.map((box) => box.height));
  const gap = cols < 2 ? minGap : Math.max(minGap, Math.min(135, (width - 24 - cols * cardWidth) / (cols - 1)));
  const rowHeight = cardHeight + (width < 500 ? 10 : 18);
  if (mode === "flow") flowPositions(boxes, edges, cols, Math.floor((height - 20) / rowHeight));
  else forcePositions(boxes, edges, cols);
  const rowCount = boxes.reduce((max, box) => Math.max(max, box.y + 1), 0);
  const pitchY = Math.max(rowHeight, Math.min(width < 500 ? 112 : 146, (height - 20) / (rowCount || 1)));
  for (const box of boxes) {
    box.x *= cardWidth + gap;
    box.y *= pitchY;
  }
  const preferredHeight = rowCount * pitchY + 10;
  return { boxes, gap, pitchY, height: Math.round(Math.min(width < 500 ? 1024 : 800, Math.max(height, preferredHeight))) };
}

export function fitBoxes(boxes: NodeBox[], width: number, height: number, padding = 12) {
  if (!boxes.length) return { x: 0, y: 0, k: 1 };
  const left = Math.min(...boxes.map((b) => b.x - b.width / 2));
  const right = Math.max(...boxes.map((b) => b.x + b.width / 2));
  const top = Math.min(...boxes.map((b) => b.y - b.height / 2));
  const bottom = Math.max(...boxes.map((b) => b.y + b.height / 2));
  const k = Math.min(1.18, Math.max(1, width - 2 * padding) / (right - left), Math.max(1, height - 2 * padding) / (bottom - top));
  return { x: (width - (left + right) * k) / 2, y: (height - (top + bottom) * k) / 2, k };
}

function rim(box: NodeBox, other: Point) {
  const dx = other.x - box.x;
  const dy = other.y - box.y;
  const ratio = 1 / Math.max(Math.abs(dx) / (box.width / 2 + 3), Math.abs(dy) / (box.height / 2 + 3), 0.001);
  return { x: box.x + dx * ratio, y: box.y + dy * ratio };
}

// Flow connections use the open channels between columns and rows. A long
// dependency bypasses intermediate cards rather than disappearing under them.
// Keep the call-count anchor on the routed path, including the horizontal
// bypass when two services are several columns apart. Omit it on self loops.
export function edgeRoute(a: NodeBox, b: NodeBox, gap: number, pitchY: number, free: boolean): { path: string; anchor?: Point } {
  if (a === b) {
    const x = a.x + a.width / 2;
    return { path: `M${x},${a.y - 8}c14,-8 14,24 2,16` };
  }
  if (free) {
    const start = rim(a, b);
    const end = rim(b, a);
    return {
      path: `M${start.x},${start.y}L${end.x},${end.y}`,
      anchor: { x: (start.x + end.x) / 2, y: (start.y + end.y) / 2 },
    };
  }
  const direction = Math.sign(b.x - a.x) || (a.x > 0 ? -1 : 1);
  const start = a.x + direction * (a.width / 2 + 1);
  const x = start + direction * gap * 0.43;
  // At t=1/2 a cubic Bézier weights endpoints and controls 1:3:3:1.
  const curve = (bend: number, end: number) => ({
    path: `M${start},${a.y}C${x},${a.y} ${bend},${b.y} ${end},${b.y}`,
    anchor: { x: (start + 3 * (x + bend) + end) / 8, y: (a.y + b.y) / 2 },
  });
  if (a.x === b.x) return curve(x, start + direction * 2);
  const end = b.x - direction * (b.width / 2 + 3);
  const targetBend = end - direction * gap * 0.42;
  if (Math.abs(b.x - a.x) <= a.width + gap + 1) {
    return curve(targetBend, end);
  }
  const mid = b.y + (a.y > b.y || b.y === 0 ? 1 : -1) * pitchY / 2;
  return {
    path: `M${start},${a.y}C${x},${a.y} ${x},${mid} ${x + direction * 8},${mid}H${targetBend - direction * 8}C${targetBend},${mid} ${targetBend},${b.y} ${end},${b.y}`,
    anchor: { x: (x + targetBend) / 2, y: mid },
  };
}
