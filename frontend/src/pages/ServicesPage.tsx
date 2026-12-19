import { useMemo, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, loadServiceCatalog, type NodeKind } from "@/lib/api";
import {
  buildNodeImpactIndex,
  compareNodeImpact,
  describeExposedSurface,
  summarizeTopologyImpact,
} from "@/lib/impactSummary";
import { LanguageBadge, NodeKindBadge, ProtocolBadge, TierBadge } from "@/components/shared/Badges";
import { EmptyState, LoadError, Skeleton } from "@/components/shared/EmptyState";
import { PlusIcon, SearchIcon } from "@/components/shared/Icons";
import { RegisterServiceModal } from "@/components/shared/RegisterServiceModal";
import {
  cn,
  formatCompact,
  formatDate,
  getNodeColor,
  nodeKindColor,
  normalizeNodeKind,
} from "@/lib/utils";

type KindFilter = "" | NodeKind;
type SortMode = "impact" | "ops" | "name";

export function ServicesPage() {
  const navigate = useNavigate();
  const [search, setSearch] = useState("");
  const [kindFilter, setKindFilter] = useState<KindFilter>("");
  const [teamFilter, setTeamFilter] = useState("");
  const [tierFilter, setTierFilter] = useState("");
  const [sortBy, setSortBy] = useState<SortMode>("impact");
  const [registerOpen, setRegisterOpen] = useState(false);

  const { data: servicesData, isLoading, error, refetch } = useQuery({
    queryKey: ["services"],
    queryFn: loadServiceCatalog,
  });

  const { data: topoData } = useQuery({
    queryKey: ["topology", ""],
    queryFn: () => api.topology(),
  });

  const { data: teamsData } = useQuery({
    queryKey: ["teams"],
    queryFn: api.listTeams,
  });

  const nodeById = useMemo(() => {
    const map = new Map<string, NonNullable<typeof topoData>["nodes"][number]>();
    for (const n of topoData?.nodes ?? []) {
      map.set(n.id, n);
    }
    return map;
  }, [topoData]);

  const impactIndex = useMemo(
    () => buildNodeImpactIndex(topoData?.nodes ?? [], topoData?.edges ?? []),
    [topoData],
  );
  const topoSummary = useMemo(
    () => summarizeTopologyImpact(topoData?.nodes ?? [], topoData?.edges ?? []),
    [topoData],
  );
  const hasRuntimeTraffic = topoSummary.hasRuntimeTraffic;

  const allServices = useMemo(() => servicesData?.services ?? [], [servicesData]);

  const kindCounts = useMemo(() => {
    const counts: Record<NodeKind, number> = { service: 0, database: 0, queue: 0, external: 0 };
    for (const s of allServices) {
      counts[normalizeNodeKind(s.kind)] += 1;
    }
    return counts;
  }, [allServices]);

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    const list = allServices.filter((s) => {
      if (kindFilter && normalizeNodeKind(s.kind) !== kindFilter) return false;
      if (teamFilter && s.owner_team_id !== teamFilter) return false;
      if (tierFilter && s.tier !== tierFilter) return false;
      if (!q) return true;
      return (
        s.name.toLowerCase().includes(q) ||
        (s.display_name || "").toLowerCase().includes(q) ||
        (s.description || "").toLowerCase().includes(q) ||
        (s.owner_team_name || "").toLowerCase().includes(q) ||
        (s.language || "").toLowerCase().includes(q) ||
        normalizeNodeKind(s.kind).includes(q) ||
        (s.runtime_needs?.inferred_owners ?? []).some((o) => o.toLowerCase().includes(q)) ||
        (s.tags ?? []).some((t) => t.toLowerCase().includes(q))
      );
    });

    const exposedCountFor = (svc: (typeof allServices)[number]) => {
      const node = nodeById.get(svc.id);
      return Math.max(
        node?.operation_count ?? 0,
        node?.exposed_route_count ?? 0,
        svc.runtime_needs?.exposed_routes?.length ?? 0,
      );
    };

    return [...list].sort((a, b) => {
      if (sortBy === "name") {
        return a.name.localeCompare(b.name);
      }
      const impactA = impactIndex.get(a.id);
      const impactB = impactIndex.get(b.id);
      const opsA = exposedCountFor(a);
      const opsB = exposedCountFor(b);
      if (sortBy === "ops") {
        if (opsB !== opsA) return opsB - opsA;
        const cDiff = (impactB?.consumerCount ?? 0) - (impactA?.consumerCount ?? 0);
        if (cDiff !== 0) return cDiff;
        return a.name.localeCompare(b.name);
      }
      return compareNodeImpact(
        {
          consumerCount: impactA?.consumerCount ?? 0,
          incomingOpCount: impactA?.incomingOpCount ?? 0,
          exposedOpCount: opsA,
          name: a.name,
          isService: normalizeNodeKind(a.kind) === "service",
        },
        {
          consumerCount: impactB?.consumerCount ?? 0,
          incomingOpCount: impactB?.incomingOpCount ?? 0,
          exposedOpCount: opsB,
          name: b.name,
          isService: normalizeNodeKind(b.kind) === "service",
        },
      );
    });
  }, [allServices, search, kindFilter, teamFilter, tierFilter, sortBy, impactIndex, nodeById]);

  const teams = teamsData?.teams ?? [];

  return (
    <div className="space-y-5 animate-enter">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold text-t1">Services &amp; Infrastructure</h1>
          <p className="text-xs text-t3">
            Catalog of discovered and registered services, databases, queues, and external APIs — with downstream callers, exposed operations, contracts &amp; runtime needs.
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Link
            to="/discovery"
            className="rounded-md border border-line-strong bg-bg-raised px-3 py-2 text-xs font-medium text-t2 transition-colors hover:border-accent/40 hover:text-accent"
          >
            Plug In / Discover
          </Link>
          <button
            type="button"
            onClick={() => setRegisterOpen(true)}
            className="inline-flex items-center gap-1.5 rounded-md bg-accent px-3.5 py-2 text-xs font-semibold text-bg transition-opacity hover:opacity-90"
          >
            <PlusIcon className="h-3.5 w-3.5" />
            <span>Register Node</span>
          </button>
        </div>
      </div>

      {/* Kind Filter Pills */}
      <div className="flex flex-wrap items-center gap-2">
        {(
          [
            { id: "", label: "All", count: allServices.length, color: undefined },
            { id: "service", label: "Services", count: kindCounts.service, color: nodeKindColor("service") },
            { id: "database", label: "Databases", count: kindCounts.database, color: nodeKindColor("database") },
            { id: "queue", label: "Queues", count: kindCounts.queue, color: nodeKindColor("queue") },
            { id: "external", label: "External", count: kindCounts.external, color: nodeKindColor("external") },
          ] as const
        ).map((k) => {
          const active = kindFilter === k.id;
          return (
            <button
              key={k.id || "all"}
              type="button"
              onClick={() => setKindFilter(k.id)}
              className={cn(
                "inline-flex items-center gap-2 rounded-lg border px-3 py-1.5 font-mono text-[11px] font-medium transition-colors",
                active
                  ? "border-accent/40 bg-accent-dim text-t1"
                  : "border-line bg-bg-raised text-t3 hover:border-line-strong hover:text-t2",
              )}
            >
              {k.color && (
                <span className="h-2 w-2 rounded-full" style={{ backgroundColor: k.color }} />
              )}
              <span>{k.label}</span>
              <span className="rounded bg-bg px-1.5 py-px text-[10px] text-t3">{k.count}</span>
            </button>
          );
        })}
      </div>

      {/* Filters Bar */}
      <div className="flex flex-wrap items-center gap-2.5 rounded-xl border border-line bg-bg-raised p-3">
        <div className="relative min-w-[220px] flex-1">
          <SearchIcon className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-t3" />
          <input
            type="text"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Filter by name, language, maintainer, team, or tag..."
            className="w-full rounded-md border border-line bg-bg py-1.5 pl-8 pr-3 text-xs text-t1 placeholder:text-t3 focus:border-line-strong"
          />
        </div>

        {teams.length > 0 && (
          <select
            value={teamFilter}
            onChange={(e) => setTeamFilter(e.target.value)}
            className="rounded-md border border-line bg-bg px-3 py-1.5 text-xs text-t2 focus:border-line-strong"
          >
            <option value="">All Teams</option>
            {teams.map((t) => (
              <option key={t.id} value={t.id}>
                {t.name}
              </option>
            ))}
          </select>
        )}

        <div className="flex items-center rounded-md border border-line bg-bg p-0.5" role="group" aria-label="Sort services">
          {(
            [
              { id: "impact", label: "Most depended on" },
              { id: "ops", label: "Most ops" },
              { id: "name", label: "Name" },
            ] as const
          ).map((opt) => (
            <button
              key={opt.id}
              type="button"
              aria-pressed={sortBy === opt.id}
              onClick={() => setSortBy(opt.id)}
              className={cn(
                "rounded px-2.5 py-1 font-mono text-[10px] uppercase tracking-wider transition-colors",
                sortBy === opt.id
                  ? "bg-accent-dim text-accent"
                  : "text-t3 hover:text-t2",
              )}
            >
              {opt.label}
            </button>
          ))}
        </div>

        <div className="flex items-center rounded-md border border-line bg-bg p-0.5">
          {(["", "critical", "standard", "internal"] as const).map((tier) => (
            <button
              key={tier || "all"}
              type="button"
              onClick={() => setTierFilter(tier)}
              className={cn(
                "rounded px-2.5 py-1 font-mono text-[10px] uppercase tracking-wider transition-colors",
                tierFilter === tier
                  ? "bg-accent-dim text-accent"
                  : "text-t3 hover:text-t2",
              )}
            >
              {tier || "All Tiers"}
            </button>
          ))}
        </div>
      </div>

      {/* Services Table */}
      {isLoading ? (
        <div className="space-y-2">
          {Array.from({ length: 5 }).map((_, i) => (
            <Skeleton key={i} className="h-14 w-full rounded-lg" />
          ))}
        </div>
      ) : error ? (
        <LoadError resource="services" error={error} retry={refetch} />
      ) : filtered.length === 0 ? (
        <EmptyState
          title="No matching services or dependencies"
          description="Plug Tessera into a repo, Docker, or Kubernetes cluster, or register a node manually."
          action={
            <div className="flex items-center gap-2">
              <Link
                to="/discovery"
                className="rounded-md bg-accent px-3.5 py-1.5 text-xs font-semibold text-bg"
              >
                Plug In / Discover
              </Link>
              <button
                type="button"
                onClick={() => setRegisterOpen(true)}
                className="rounded-md border border-line-strong bg-bg-raised px-3.5 py-1.5 text-xs font-medium text-t1"
              >
                Register Node
              </button>
            </div>
          }
        />
      ) : (
        <div className="overflow-hidden rounded-xl border border-line bg-bg-raised">
          <div className="overflow-x-auto">
            <table className="w-full text-left">
              <thead>
                <tr className="border-b border-line bg-bg/60 font-mono text-[10px] uppercase tracking-wider text-t3">
                  <th className="px-4 py-3 font-medium">Node</th>
                  <th className="px-4 py-3 font-medium">Kind / Tech</th>
                  <th className="px-4 py-3 font-medium">Ownership</th>
                  <th className="px-4 py-3 font-medium">Exposes / Protocols</th>
                  <th className="px-4 py-3 font-medium text-right">Ops</th>
                  <th className="px-4 py-3 font-medium text-right">Callers</th>
                  <th className="px-4 py-3 font-medium text-right">Calls Out</th>
                  {hasRuntimeTraffic && (
                    <th className="px-4 py-3 font-medium text-right">Traced Calls</th>
                  )}
                  <th className="px-4 py-3 font-medium text-right">Status</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line/70 text-xs">
                {filtered.map((svc) => {
                  const node = nodeById.get(svc.id);
                  const impact = impactIndex.get(svc.id);
                  const kind = normalizeNodeKind(svc.kind || node?.kind);
                  const lang = svc.language || node?.language;
                  const maintainers =
                    svc.runtime_needs?.inferred_owners?.length
                      ? svc.runtime_needs.inferred_owners
                      : (node?.inferred_owners ?? []);
                  const needsCount =
                    node?.needs_count ??
                    ((svc.runtime_needs?.databases?.length ?? 0) +
                      (svc.runtime_needs?.queues?.length ?? 0) +
                      (svc.runtime_needs?.external_apis?.length ?? 0) +
                      (svc.runtime_needs?.env_vars?.length ?? 0));
                  const surface = describeExposedSurface(
                    node ?? { kind },
                    svc.runtime_needs?.exposed_routes,
                  );
                  const consumerCount = impact?.consumerCount ?? 0;
                  const incomingOpCount = impact?.incomingOpCount ?? 0;
                  const dependencyCount = impact?.dependencyCount ?? 0;

                  return (
                    <tr
                      key={svc.id}
                      onClick={() => navigate(`/services/${svc.id}`)}
                      className="cursor-pointer transition-colors hover:bg-bg-hover/60"
                    >
                      <td className="px-4 py-3">
                        <div className="flex items-center gap-2.5">
                          <span
                            className="h-2.5 w-2.5 shrink-0 rounded-full"
                            style={{ backgroundColor: getNodeColor(svc) }}
                          />
                          <div className="min-w-0">
                            <div className="flex items-center gap-2">
                              <Link
                                to={`/services/${svc.id}`}
                                onClick={(e) => e.stopPropagation()}
                                className="font-mono text-xs font-semibold text-t1 hover:text-accent"
                              >
                                {svc.name}
                              </Link>
                              {kind === "service" && <TierBadge tier={svc.tier} />}
                            </div>
                            {svc.description ? (
                              <p className="mt-0.5 max-w-md truncate text-[11px] text-t3">
                                {svc.description}
                              </p>
                            ) : needsCount > 0 ? (
                              <p className="mt-0.5 font-mono text-[10.5px] text-t3">
                                {needsCount} runtime need{needsCount === 1 ? "" : "s"} detected
                              </p>
                            ) : null}
                          </div>
                        </div>
                      </td>
                      <td className="px-4 py-3">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <NodeKindBadge kind={kind} />
                          {lang && <LanguageBadge language={lang} />}
                        </div>
                      </td>
                      <td className="px-4 py-3 text-t2">
                        {svc.owner_team_name ? (
                          <span>{svc.owner_team_name}</span>
                        ) : maintainers.length > 0 ? (
                          <span className="font-mono text-[11px] text-accent">
                            {maintainers.slice(0, 2).join(", ")}
                            {maintainers.length > 2 ? ` +${maintainers.length - 2}` : ""}
                          </span>
                        ) : (
                          <span className="text-t3">Unassigned</span>
                        )}
                      </td>
                      <td className="px-4 py-3">
                        <div className="flex flex-wrap gap-1">
                          {surface.protocols.map((p) => (
                            <ProtocolBadge key={p} protocol={p} />
                          ))}
                          {surface.workflowCount > 0 && (
                            <span className="rounded border border-accent/25 bg-accent-dim px-1.5 py-0.5 font-mono text-[10px] text-accent">
                              {surface.workflowCount} {surface.workflowCount === 1 ? "workflow" : "workflows"}
                            </span>
                          )}
                          {surface.topicCount > 0 && (
                            <span className="rounded border border-amber/30 bg-amber-dim px-1.5 py-0.5 font-mono text-[10px] text-amber">
                              {surface.topicCount} {surface.topicCount === 1 ? "topic" : "topics"}
                            </span>
                          )}
                          {surface.protocols.length === 0 && surface.codeRouteCount > 0 && (
                            <span className="rounded border border-accent/25 bg-accent-dim px-1.5 py-0.5 font-mono text-[10px] text-accent">
                              {surface.codeRouteCount} {surface.codeRouteCount === 1 ? "code route" : "code routes"}
                            </span>
                          )}
                          {surface.protocols.length === 0 &&
                            surface.workflowCount === 0 &&
                            surface.topicCount === 0 &&
                            surface.codeRouteCount === 0 && (
                              <span className="font-mono text-[10px] text-t3">
                                {kind === "service" ? "no contracts" : kind}
                              </span>
                            )}
                        </div>
                      </td>
                      <td className="px-4 py-3 text-right font-mono text-t2">
                        {surface.totalExposedOps}
                      </td>
                      <td className="px-4 py-3 text-right font-mono">
                        {consumerCount > 0 ? (
                          <div className="flex flex-col items-end">
                            <span className="font-semibold text-accent">{consumerCount}</span>
                            {incomingOpCount > 0 && (
                              <span className="text-[10px] text-t3">
                                {incomingOpCount} {incomingOpCount === 1 ? "op" : "ops"}
                              </span>
                            )}
                          </div>
                        ) : (
                          <span className="text-t3">0</span>
                        )}
                      </td>
                      <td className="px-4 py-3 text-right font-mono">
                        <span className={dependencyCount > 0 ? "text-t1" : "text-t3"}>
                          {dependencyCount}
                        </span>
                      </td>
                      {hasRuntimeTraffic && (
                        <td className="px-4 py-3 text-right font-mono text-t1">
                          {formatCompact(node?.observed_calls ?? 0)}
                        </td>
                      )}
                      <td className="px-4 py-3 text-right">
                        {node?.has_pending_breaking ? (
                          <span className="inline-flex items-center gap-1.5 rounded border border-red/30 bg-red-dim px-2 py-0.5 font-mono text-[10px] text-red">
                            <span className="h-1.5 w-1.5 rounded-full bg-red animate-pulse" />
                            Breaking CS
                          </span>
                        ) : (
                          <span className="font-mono text-[10.5px] text-t3">
                            {svc.updated_at ? formatDate(svc.updated_at) : "healthy"}
                          </span>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}

      <RegisterServiceModal
        open={registerOpen}
        onClose={() => setRegisterOpen(false)}
        onCreated={(svc) => navigate(`/services/${svc.id}`)}
      />
    </div>
  );
}
