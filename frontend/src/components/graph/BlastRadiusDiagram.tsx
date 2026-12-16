import { useMemo } from "react";
import { Link } from "react-router-dom";
import type { BlastRadiusHop, BlastRadiusResult } from "@/lib/api";
import { formatCompact, getTeamColor } from "@/lib/utils";

// The linked list below retains full labels at every screen size.
function svgLabel(value: string, capacity: number) {
  const chars = Array.from(value);
  return chars.length <= capacity ? value : chars.slice(0, capacity - 1).join("") + "…";
}

function formatRepoProvenance(repoPath?: string, repoUrl?: string): string | undefined {
  if (repoPath) return repoPath;
  if (!repoUrl) return undefined;
  const cleaned = repoUrl.replace(/\.git$/i, "").replace(/\/+$/, "");
  const parts = cleaned.split(/[/:]/).filter(Boolean);
  if (parts.length >= 2) {
    return `${parts[parts.length - 2]}/${parts[parts.length - 1]}`;
  }
  return cleaned;
}

interface Props {
  blast: BlastRadiusResult;
}

export function BlastRadiusDiagram({ blast }: Props) {
  const hopsByDepth = useMemo(() => {
    const map = new Map<number, BlastRadiusHop[]>();
    for (const h of blast.impacted_services ?? []) {
      const d = h.depth || 1;
      if (!map.has(d)) map.set(d, []);
      map.get(d)!.push(h);
    }
    return Array.from(map.entries()).sort((a, b) => a[0] - b[0]);
  }, [blast.impacted_services]);

  const hasObservedCalls = (blast.total_observed_calls ?? 0) > 0;
  const totalOpLinks = useMemo(
    () => (blast.impacted_services ?? []).reduce((sum, h) => sum + (h.operations?.length ?? 0), 0),
    [blast.impacted_services],
  );
  const totalCallSites = useMemo(
    () => (blast.impacted_services ?? []).reduce((sum, h) => sum + (h.call_sites?.length ?? 0), 0),
    [blast.impacted_services],
  );

  const maxBarMetric = useMemo(() => {
    let m = 1;
    for (const h of blast.impacted_services ?? []) {
      const value = hasObservedCalls ? h.observed_calls : (h.operations?.length ?? 0);
      if (value > m) m = value;
    }
    return m;
  }, [blast.impacted_services, hasObservedCalls]);

  // SVG layered hop topology diagram
  const svgGeom = useMemo(() => {
    const colWidth = 230;
    const cols = 1 + hopsByDepth.length;
    const width = cols * colWidth - 20;
    const maxNodesInCol = Math.max(1, ...hopsByDepth.map(([, list]) => list.length));
    const rowH = 74;
    const height = Math.max(170, maxNodesInCol * rowH + 64);

    const positions = new Map<string, { x: number; y: number }>();
    positions.set(blast.source_service_id, { x: 105, y: height / 2 });

    hopsByDepth.forEach(([, list], colIdx) => {
      const x = 105 + (colIdx + 1) * colWidth;
      const totalH = (list.length - 1) * rowH;
      list.forEach((hop, rowIdx) => {
        const y = height / 2 - totalH / 2 + rowIdx * rowH;
        positions.set(hop.service_id, { x, y });
      });
    });

    return { width, height, positions, colWidth };
  }, [blast.source_service_id, hopsByDepth]);

  if (!blast.impacted_services || blast.impacted_services.length === 0) {
    return (
      <div className="rounded-lg border border-line bg-bg-raised px-5 py-8 text-center">
        <p className="text-sm font-medium text-t1">No downstream consumers found</p>
        <p className="mt-1 text-xs text-t3">
          No mapped dependencies point to{" "}
          <span className="font-mono text-t2">{blast.source_service_name}</span>.
        </p>
      </div>
    );
  }

  return (
    <div className="min-w-0 space-y-4 [overflow-wrap:anywhere]">
      {/* KPI Strip */}
      <div className="grid gap-2 sm:grid-cols-3">
        <div className="flex items-center justify-between gap-2 rounded-lg border border-line bg-bg-surface px-3.5 py-2.5 sm:block">
          <p className="text-xs font-medium text-t2">Impacted Services</p>
          <p className="text-lg font-semibold tabular-nums sm:mt-1 text-red">{blast.total_services}</p>
        </div>
        <div className="flex items-center justify-between gap-2 rounded-lg border border-line bg-bg-surface px-3.5 py-2.5 sm:block">
          <p className="text-xs font-medium text-t2">
            {blast.total_teams > 0 ? "Affected Teams" : "Call Sites at Risk"}
          </p>
          <p className="text-lg font-semibold tabular-nums sm:mt-1 text-amber">
            {blast.total_teams > 0 ? blast.total_teams : formatCompact(totalCallSites)}
          </p>
        </div>
        <div className="flex items-center justify-between gap-2 rounded-lg border border-line bg-bg-surface px-3.5 py-2.5 sm:block">
          <p className="text-xs font-medium text-t2">
            {hasObservedCalls ? "Observed Calls at Risk" : "Operation Links at Risk"}
          </p>
          <p className="text-lg font-semibold tabular-nums sm:mt-1 text-t1">
            {hasObservedCalls ? formatCompact(blast.total_observed_calls) : formatCompact(totalOpLinks)}
          </p>
        </div>
      </div>

      <p className="text-xs text-t3 sm:hidden">Scroll across the diagram to follow the impact downstream.</p>
      <div role="region" aria-label="Downstream impact diagram" tabIndex={0}
        className="topology-canvas max-h-[60dvh] overflow-auto rounded-lg border border-line p-3">
        <svg
          aria-label={`Impact of changing ${blast.source_service_name} on ${blast.total_services} services. Full details below.`}
          role="img"
          width={svgGeom.width}
          height={svgGeom.height}
          className="block min-w-full"
          viewBox={`0 0 ${svgGeom.width} ${svgGeom.height}`}
        >
          <defs>
            {["red", "amber"].map((color) => (
              <marker key={color} id={`blast-arrow-${color}`} viewBox="0 0 10 8" refX="8" refY="4" markerWidth="6" markerHeight="5" orient="auto">
                <path d="M 0 1 L 8 4 L 0 7 Z" fill={`var(--${color})`} />
              </marker>
            ))}
          </defs>

          {/* Column headers */}
          <text x={105} y={20} textAnchor="middle" fill="var(--text-3)" fontSize="11" className="font-mono">
            SOURCE
          </text>
          {hopsByDepth.map(([depth], idx) => (
            <text
              key={depth}
              x={105 + (idx + 1) * svgGeom.colWidth}
              y={20}
              textAnchor="middle"
              fill={depth === 1 ? "var(--red)" : "var(--amber)"}
              fontSize="11"
              className="font-mono"
            >
              {depth === 1 ? "HOP 1 · DIRECT" : `HOP ${depth} · TRANSITIVE`}
            </text>
          ))}

          {/* Curved Bezier Connectors */}
          {blast.impacted_services.map((hop) => {
            const from = svgGeom.positions.get(hop.via_service_id) ?? svgGeom.positions.get(blast.source_service_id);
            const to = svgGeom.positions.get(hop.service_id);
            if (!from || !to) return null;
            const x1 = from.x + 82;
            const y1 = from.y;
            const x2 = to.x - 86;
            const y2 = to.y;
            const cx = (x1 + x2) / 2;
            const isDirect = hop.depth === 1;
            return (
              <path
                key={`${hop.via_service_id}-${hop.service_id}`}
                d={`M ${x1} ${y1} C ${cx} ${y1}, ${cx} ${y2}, ${x2} ${y2}`}
                fill="none"
                stroke={isDirect ? "var(--red)" : "var(--amber)"}
                strokeOpacity={isDirect ? 0.65 : 0.45}
                strokeWidth={Math.min(
                  3,
                  Math.max(
                    1.3,
                    1 + Math.log10((hasObservedCalls ? hop.observed_calls || 1 : Math.max(1, hop.operations?.length ?? 1)) + 1) * 0.35,
                  ),
                )}
                strokeDasharray={isDirect ? undefined : "4 4"}
                markerEnd={isDirect ? "url(#blast-arrow-red)" : "url(#blast-arrow-amber)"}
              />
            );
          })}

          {/* Source Service Card */}
          {(() => {
            const pos = svgGeom.positions.get(blast.source_service_id)!;
            return (
              <g transform={`translate(${pos.x - 80}, ${pos.y - 24})`}>
                <title>{blast.source_service_name} · {blast.operation_filter || "all operations"}</title>
                <rect
                  width={160}
                  height={48}
                  rx={8}
                  fill="var(--bg-surface)"
                  stroke="var(--accent)"
                  strokeWidth={1.5}
                />
                <circle cx={14} cy={24} r={4} fill="var(--accent)" />
                <text x={26} y={21} fill="var(--text-1)" fontSize="12" fontWeight="600" className="font-mono">
                  {svgLabel(blast.source_service_name, 17)}
                </text>
                <text x={26} y={35} fill="var(--accent)" fontSize="11" className="font-mono">
                  {blast.operation_filter ? svgLabel(blast.operation_filter, 19) : "all operations"}
                </text>
              </g>
            );
          })()}

          {/* Downstream Impacted Cards */}
          {blast.impacted_services.map((hop) => {
            const pos = svgGeom.positions.get(hop.service_id);
            if (!pos) return null;
            const teamCol = getTeamColor(hop.owner_team_id || hop.owner_team_name);
            const opCount = hop.operations?.length ?? 0;
            const barMetric = hasObservedCalls ? hop.observed_calls || 0 : opCount;
            const barW = (barMetric / maxBarMetric) * 136;
            const metricLabel = hasObservedCalls
              ? formatCompact(hop.observed_calls)
              : `${opCount} ${opCount === 1 ? "op" : "ops"}`;
            return (
              <g key={hop.service_id} transform={`translate(${pos.x - 80}, ${pos.y - 26})`}>
                <title>{hop.service_name} · {hop.owner_team_name || "Unassigned"}</title>
                <rect
                  width={164}
                  height={52}
                  rx={8}
                  fill="var(--bg-surface)"
                  stroke={hop.depth === 1 ? "var(--red)" : "var(--amber)"}
                  strokeOpacity={0.6}
                  strokeWidth={1.2}
                />
                <circle cx={14} cy={17} r={3.5} fill={teamCol} />
                <text x={24} y={20} fill="var(--text-1)" fontSize="12" fontWeight="500" className="font-mono">
                  {svgLabel(hop.service_name, 18)}
                </text>
                <text x={14} y={34} fill="var(--text-2)" fontSize="11" className="font-mono">
                  {svgLabel(hop.owner_team_name || "Unassigned", 13)}
                </text>
                <text x={152} y={34} textAnchor="end" fill="var(--text-1)" fontSize="11" className="font-mono">
                  {metricLabel}
                </text>
                {/* Relative impact bar */}
                <rect x={14} y={41} width={136} height={3.5} rx={2} fill="var(--line-strong)" />
                <rect
                  x={14}
                  y={41}
                  width={barW}
                  height={3.5}
                  rx={2}
                  fill={hop.depth === 1 ? "var(--red)" : "var(--amber)"}
                />
              </g>
            );
          })}
        </svg>
      </div>

      {/* Hop Breakdown Cards */}
      <div className="space-y-3">
        {hopsByDepth.map(([depth, hops]) => (
          <div key={depth} className="rounded-lg border border-line bg-bg-raised p-3.5">
            <div className="mb-2.5 flex flex-wrap items-center justify-between gap-1">
              <span className="text-xs font-semibold text-t2">
                Hop {depth} — {depth === 1 ? "Direct Consumers" : "Transitive Downstream"}
              </span>
              <span className="font-mono text-2xs text-t3">{hops.length} {hops.length === 1 ? "service" : "services"}</span>
            </div>
            <div className="grid gap-2 sm:grid-cols-2">
              {hops.map((hop) => {
                const opCount = hop.operations?.length ?? 0;
                const callSites = hop.call_sites ?? [];
                const sources = hop.sources ?? [];
                const provenance = formatRepoProvenance(hop.repo_path, hop.repo_url);
                return (
                  <Link
                    key={hop.service_id}
                    to={`/services/${hop.service_id}`}
                    className="group flex min-w-0 flex-col justify-between gap-2 rounded-md border border-line bg-bg px-3 py-2.5 transition-colors hover:border-line-strong"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex min-w-0 items-center gap-2">
                        <span
                          className="h-2 w-2 shrink-0 rounded-full"
                          style={{ backgroundColor: getTeamColor(hop.owner_team_id || hop.owner_team_name) }}
                        />
                        <span className="truncate font-mono text-xs font-medium text-t1 group-hover:text-accent">
                          {hop.service_name}
                        </span>
                      </div>
                      <span className="shrink-0 font-mono text-2xs text-t2">
                        {hop.observed_calls > 0
                          ? `${formatCompact(hop.observed_calls)} calls`
                          : `${opCount} ${opCount === 1 ? "op link" : "op links"}`}
                      </span>
                    </div>

                    <div className="flex flex-wrap items-center justify-between gap-2 text-2xs text-t3">
                      <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                        <span>{hop.owner_team_name || "Unassigned"}</span>
                        {provenance && (
                          <span className="truncate font-mono text-[10px] text-t3" title={provenance}>
                            · {provenance}
                          </span>
                        )}
                      </div>
                      {sources.length > 0 && (
                        <div className="flex flex-wrap gap-1">
                          {sources.map((src) => (
                            <span
                              key={src}
                              className="rounded border border-line bg-bg-surface px-1.5 py-px font-mono text-[9.5px] uppercase text-t3"
                            >
                              {src}
                            </span>
                          ))}
                        </div>
                      )}
                    </div>

                    {opCount > 0 && (
                      <div className="flex flex-wrap gap-1">
                        {(hop.operations ?? []).slice(0, 3).map((op) => (
                          <span
                            key={op}
                            className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-2xs text-t2"
                          >
                            {op}
                          </span>
                        ))}
                        {opCount > 3 && (
                          <span className="font-mono text-2xs text-t3">+{opCount - 3}</span>
                        )}
                      </div>
                    )}

                    {callSites.length > 0 && (
                      <div className="space-y-0.5 border-t border-line/60 pt-1.5 font-mono text-[10px] text-t3">
                        {callSites.slice(0, 4).map((site) => (
                          <p key={site} className="truncate" title={site}>
                            {site}
                          </p>
                        ))}
                        {callSites.length > 4 && (
                          <p className="text-[9.5px] text-accent">
                            +{callSites.length - 4} more call {callSites.length - 4 === 1 ? "site" : "sites"}
                          </p>
                        )}
                      </div>
                    )}
                  </Link>
                );
              })}
            </div>
          </div>
        ))}
      </div>
    </div>
  );
}
