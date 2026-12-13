import { type ClassValue, clsx } from "clsx";
import { twMerge } from "tailwind-merge";
import type { NodeKind } from "./api";

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}

export const NODE_KIND_COLORS: Record<NodeKind, string> = {
  service: "#5eead4",  // crisp teal-mint
  database: "#818cf8", // rich indigo/violet
  queue: "#fbbf24",    // amber
  external: "#f472b6", // rose/pink
};

export function normalizeNodeKind(kind?: string): NodeKind {
  switch ((kind || "").toLowerCase()) {
    case "database":
      return "database";
    case "queue":
      return "queue";
    case "external":
      return "external";
    default:
      return "service";
  }
}

export function nodeKindColor(kind?: string): string {
  return NODE_KIND_COLORS[normalizeNodeKind(kind)];
}

export function nodeKindLabel(kind?: string): string {
  switch (normalizeNodeKind(kind)) {
    case "database":
      return "Database";
    case "queue":
      return "Queue";
    case "external":
      return "External";
    default:
      return "Service";
  }
}

export const TEAM_COLORS = [
  "#5eead4", // teal-mint
  "#818cf8", // indigo
  "#f472b6", // pink
  "#fb923c", // orange
  "#a3e635", // lime
  "#facc15", // yellow
  "#c084fc", // purple
  "#38bdf8", // sky
  "#f87171", // red
  "#34d399", // emerald
] as const;

/** Stable deterministic team color; defaults to crisp #5eead4 teal-mint when unassigned */
export function getTeamColor(key: string | undefined, indexMap?: Map<string, number>): string {
  if (!key) return "#5eead4";
  if (indexMap) {
    if (!indexMap.has(key)) {
      indexMap.set(key, indexMap.size);
    }
    return TEAM_COLORS[indexMap.get(key)! % TEAM_COLORS.length];
  }
  let hash = 0;
  for (let i = 0; i < key.length; i++) {
    hash = (hash * 31 + key.charCodeAt(i)) >>> 0;
  }
  return TEAM_COLORS[hash % TEAM_COLORS.length];
}

/** Accent color for any topology node: kind-colored for DB/queue/external, team-colored (or crisp #5eead4) for services */
export function getNodeColor(
  node: {
    kind?: string;
    team_id?: string;
    team_name?: string;
    owner_team_id?: string;
    owner_team_name?: string;
  },
  teamIndexMap?: Map<string, number>,
): string {
  const kind = normalizeNodeKind(node.kind);
  if (kind !== "service") {
    return NODE_KIND_COLORS[kind];
  }
  const teamKey = node.team_id || node.owner_team_id || node.team_name || node.owner_team_name;
  return teamKey ? getTeamColor(teamKey, teamIndexMap) : "#5eead4";
}

export function formatDate(date: string | Date | undefined | null): string {
  if (!date) return "—";
  const d = typeof date === "string" ? new Date(date) : date;
  if (Number.isNaN(d.getTime())) return "—";
  const now = new Date();
  const diffMs = now.getTime() - d.getTime();
  const diffMin = Math.floor(diffMs / 60000);
  const diffHr = Math.floor(diffMs / 3600000);
  const diffDay = Math.floor(diffMs / 86400000);

  if (diffMs < 0) {
    return d.toLocaleDateString("en-US", { month: "short", day: "numeric" });
  }
  if (diffMin < 1) return "just now";
  if (diffMin < 60) return `${diffMin}m ago`;
  if (diffHr < 24) return `${diffHr}h ago`;
  if (diffDay < 7) return `${diffDay}d ago`;

  return d.toLocaleDateString("en-US", {
    month: "short",
    day: "numeric",
    year: d.getFullYear() !== now.getFullYear() ? "numeric" : undefined,
  });
}

export function formatTimestamp(date: string | Date | undefined | null): string {
  if (!date) return "—";
  const d = typeof date === "string" ? new Date(date) : date;
  if (Number.isNaN(d.getTime())) return "—";
  return d.toLocaleString("en-US", {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  });
}

export function formatCompact(n: number | undefined | null): string {
  const v = n ?? 0;
  if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(1)}M`;
  if (v >= 1_000) return `${(v / 1_000).toFixed(v >= 10_000 ? 0 : 1)}k`;
  return String(v);
}

export function formatLatency(ms: number | undefined | null): string {
  if (ms == null || Number.isNaN(ms) || ms <= 0) return "—";
  if (ms >= 1000) return `${(ms / 1000).toFixed(2)}s`;
  return `${Math.round(ms)}ms`;
}

export function formatErrorRate(errors: number | undefined, calls: number | undefined): string {
  const c = calls ?? 0;
  const e = errors ?? 0;
  if (c <= 0) return "0.00%";
  const pct = (e / c) * 100;
  if (pct === 0) return "0.00%";
  if (pct < 0.01) return "<0.01%";
  return `${pct.toFixed(2)}%`;
}

export function protocolColor(protocol: string): string {
  switch (protocol.toLowerCase()) {
    case "openapi":
      return "#5eead4";
    case "grpc":
      return "#818cf8";
    case "graphql":
      return "#f472b6";
    case "asyncapi":
      return "#fb923c";
    case "json_schema":
      return "#38bdf8";
    default:
      return "#a1a1aa";
  }
}

export function protocolLabel(protocol: string): string {
  switch (protocol.toLowerCase()) {
    case "openapi":
      return "OpenAPI";
    case "grpc":
      return "gRPC";
    case "graphql":
      return "GraphQL";
    case "asyncapi":
      return "AsyncAPI";
    case "json_schema":
      return "JSON Schema";
    default:
      return protocol;
  }
}

export function driftKindLabel(kind: string): string {
  switch (kind) {
    case "shadow_operation":
      return "Shadow Operation";
    case "zombie_operation":
      return "Zombie Endpoint";
    case "undeclared_consumer":
      return "Undeclared Consumer";
    case "stale_dependency":
      return "Stale Dependency";
    case "slo_breach":
      return "SLO Breach";
    default:
      return kind.replace(/_/g, " ");
  }
}

export function extractErrorMessage(err: unknown): string {
  if (err instanceof Error) {
    try {
      const parsed = JSON.parse(err.message);
      if (parsed && typeof parsed.error === "string") return parsed.error;
    } catch {
      // plain text
    }
    return err.message;
  }
  return String(err);
}
