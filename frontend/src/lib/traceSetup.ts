export const TRACE_REFRESH_SECONDS = 5;

export function traceRefreshIntervals(exploring: boolean, watching: boolean, teamFilter: string) {
  const traceRefresh = exploring && watching ? TRACE_REFRESH_SECONDS * 1000 : false;
  // Stats runs its own drift analysis. The unfiltered map and full drift
  // report already include all the counters that change with incoming spans.
  return { traceRefresh, statsRefresh: teamFilter ? traceRefresh : false } as const;
}

export interface MapTraffic {
  serverRequests: number;
  edgeCalls: number;
}

export function traceStatus(traffic?: MapTraffic) {
  if (!traffic) return "Waiting for map data";
  const { serverRequests, edgeCalls } = traffic;
  return [
    `${serverRequests.toLocaleString()} server ${serverRequests === 1 ? "request" : "requests"}`,
    `${edgeCalls.toLocaleString()} ${edgeCalls === 1 ? "call" : "calls"} between nodes on this map`,
  ].join(" · ");
}

// Use a signal-specific endpoint so a local trial only redirects traces.
export function traceSettings(origin: string) {
  return [
    `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=${origin}/v1/traces`,
    "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf",
  ].join("\n");
}
