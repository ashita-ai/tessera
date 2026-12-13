import { useMemo } from "react";
import { Link } from "react-router-dom";
import type { BlastRadiusHop, BlastRadiusResult } from "@/lib/api";
import { formatCompact, getTeamColor } from "@/lib/utils";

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

  const maxCalls = useMemo(() => {
    let m = 1;
    for (const h of blast.impacted_services ?? []) {
      if (h.observed_calls > m) m = h.observed_calls;
    }
    return m;
  }, [blast.impacted_services]);

  // SVG layered hop topology diagram
  const svgGeom = useMemo(() => {
    const colWidth = 230;
    const cols = 1 + hopsByDepth.length;
    const width = Math.max(580, cols * colWidth + 40);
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
        <p className="text-xs font-medium text-t2">Zero downstream consumers impacted</p>
        <p className="mt-1 text-[11px] text-t3">
          No declared or OTLP-observed downstream services depend on{" "}
          <span className="font-mono text-t2">{blast.source_service_name}</span>.
        </p>
      </div>
    );
  }

  return (
    <div className="space-y-4">
      {/* KPI Strip */}
      <div className="grid grid-cols-3 gap-3">
        <div className="rounded-lg border border-line bg-bg-raised px-3.5 py-2.5">
          <p className="text-[10px] font-medium uppercase tracking-widest text-t3">Impacted Services</p>
          <p className="mt-0.5 font-mono text-lg font-semibold text-red">{blast.total_services}</p>
        </div>
        <div className="rounded-lg border border-line bg-bg-raised px-3.5 py-2.5">
          <p className="text-[10px] font-medium uppercase tracking-widest text-t3">Affected Teams</p>
          <p className="mt-0.5 font-mono text-lg font-semibold text-amber">{blast.total_teams}</p>
        </div>
        <div className="rounded-lg border border-line bg-bg-raised px-3.5 py-2.5">
          <p className="text-[10px] font-medium uppercase tracking-widest text-t3">Observed Calls at Risk</p>
          <p className="mt-0.5 font-mono text-lg font-semibold text-t1">
            {formatCompact(blast.total_observed_calls)}
          </p>
        </div>
      </div>

      {/* Layered SVG Hop Diagram */}
      <div className="overflow-x-auto rounded-lg border border-line bg-bg p-3">
        <svg
          width={svgGeom.width}
          height={svgGeom.height}
          className="block min-w-full"
          viewBox={`0 0 ${svgGeom.width} ${svgGeom.height}`}
        >
          <defs>
            <pattern id="blast-grid" width="32" height="32" patternUnits="userSpaceOnUse">
              <path d="M 32 0 L 0 0 0 32" fill="none" stroke="#18181b" strokeWidth="1" />
            </pattern>
            <marker id="blast-arrow" viewBox="0 0 10 8" refX="8" refY="4" markerWidth="6" markerHeight="5" orient="auto">
              <path d="M 0 1 L 8 4 L 0 7 Z" fill="#f87171" fillOpacity="0.7" />
            </marker>
          </defs>

          <rect width={svgGeom.width} height={svgGeom.height} fill="url(#blast-grid)" rx="6" />

          {/* Column headers */}
          <text x={105} y={20} textAnchor="middle" fill="#71717a" fontSize="9.5" fontFamily="'IBM Plex Mono', monospace">
            SOURCE
          </text>
          {hopsByDepth.map(([depth], idx) => (
            <text
              key={depth}
              x={105 + (idx + 1) * svgGeom.colWidth}
              y={20}
              textAnchor="middle"
              fill={depth === 1 ? "#f87171" : "#fbbf24"}
              fontSize="9.5"
              fontFamily="'IBM Plex Mono', monospace"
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
                stroke={isDirect ? "#f87171" : "#fbbf24"}
                strokeOpacity={isDirect ? 0.65 : 0.45}
                strokeWidth={Math.min(3, Math.max(1.3, 1 + Math.log10((hop.observed_calls || 1) + 1) * 0.35))}
                strokeDasharray={isDirect ? undefined : "4 4"}
                markerEnd="url(#blast-arrow)"
              />
            );
          })}

          {/* Source Service Card */}
          {(() => {
            const pos = svgGeom.positions.get(blast.source_service_id)!;
            return (
              <g transform={`translate(${pos.x - 80}, ${pos.y - 24})`}>
                <rect
                  width={160}
                  height={48}
                  rx={8}
                  fill="#111113"
                  stroke="#5eead4"
                  strokeWidth={1.5}
                />
                <circle cx={14} cy={24} r={4} fill="#5eead4" />
                <text x={26} y={21} fill="#fafafa" fontSize="11" fontWeight="600" fontFamily="'IBM Plex Mono', monospace">
                  {blast.source_service_name.slice(0, 17)}
                </text>
                <text x={26} y={35} fill="#5eead4" fontSize="9.5" fontFamily="'IBM Plex Mono', monospace">
                  {blast.operation_filter ? blast.operation_filter.slice(0, 20) : "all operations"}
                </text>
              </g>
            );
          })()}

          {/* Downstream Impacted Cards */}
          {blast.impacted_services.map((hop) => {
            const pos = svgGeom.positions.get(hop.service_id);
            if (!pos) return null;
            const teamCol = getTeamColor(hop.owner_team_id || hop.owner_team_name);
            const barW = Math.max(8, Math.round((hop.observed_calls / maxCalls) * 124));
            return (
              <g key={hop.service_id} transform={`translate(${pos.x - 80}, ${pos.y - 26})`}>
                <rect
                  width={164}
                  height={52}
                  rx={8}
                  fill="#111113"
                  stroke={hop.depth === 1 ? "rgba(248,113,113,0.45)" : "rgba(251,191,36,0.35)"}
                  strokeWidth={1.2}
                />
                <circle cx={14} cy={17} r={3.5} fill={teamCol} />
                <text x={24} y={20} fill="#fafafa" fontSize="11" fontWeight="500" fontFamily="'IBM Plex Mono', monospace">
                  {hop.service_name.slice(0, 17)}
                </text>
                <text x={14} y={34} fill="#a1a1aa" fontSize="9" fontFamily="'DM Sans', sans-serif">
                  {hop.owner_team_name || "Unassigned"}
                </text>
                <text x={152} y={34} textAnchor="end" fill="#fafafa" fontSize="9.5" fontFamily="'IBM Plex Mono', monospace">
                  {formatCompact(hop.observed_calls)}
                </text>
                {/* Call volume bar */}
                <rect x={14} y={41} width={136} height={3.5} rx={2} fill="#18181b" />
                <rect
                  x={14}
                  y={41}
                  width={barW}
                  height={3.5}
                  rx={2}
                  fill={hop.depth === 1 ? "#f87171" : "#fbbf24"}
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
            <div className="mb-2.5 flex items-center justify-between">
              <span className="font-mono text-[11px] font-medium uppercase tracking-wider text-t2">
                Hop {depth} — {depth === 1 ? "Direct Consumers" : "Transitive Downstream"}
              </span>
              <span className="font-mono text-[11px] text-t3">{hops.length} service(s)</span>
            </div>
            <div className="grid gap-2 sm:grid-cols-2">
              {hops.map((hop) => (
                <Link
                  key={hop.service_id}
                  to={`/services/${hop.service_id}`}
                  className="group flex flex-col justify-between rounded-md border border-line bg-bg px-3 py-2.5 transition-colors hover:border-line-strong"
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
                    <span className="shrink-0 font-mono text-[11px] text-t2">
                      {formatCompact(hop.observed_calls)} calls
                    </span>
                  </div>
                  <div className="mt-1.5 flex flex-wrap items-center justify-between gap-2 text-[11px] text-t3">
                    <span>{hop.owner_team_name || "Unassigned"}</span>
                    <div className="flex flex-wrap gap-1">
                      {(hop.operations ?? []).slice(0, 2).map((op) => (
                        <span
                          key={op}
                          className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t2"
                        >
                          {op}
                        </span>
                      ))}
                      {(hop.operations?.length ?? 0) > 2 && (
                        <span className="font-mono text-[10px] text-t3">
                          +{hop.operations.length - 2}
                        </span>
                      )}
                    </div>
                  </div>
                </Link>
              ))}
            </div>
          </div>
        ))}
      </div>
    </div>
  );
}
