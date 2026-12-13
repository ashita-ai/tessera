import { useMemo, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type AuditEvent, type GraphNode } from "@/lib/api";
import { StatCard } from "@/components/shared/StatCard";
import { ActivityFeed, type ActivityItem } from "@/components/shared/ActivityFeed";
import { ServiceTopologyGraph } from "@/components/graph/ServiceTopologyGraph";
import {
  LanguageBadge,
  NodeKindBadge,
  ProtocolBadge,
  SeverityBadge,
  StatusBadge,
  TierBadge,
} from "@/components/shared/Badges";
import {
  ArrowRightIcon,
  CloseIcon,
  DockerIcon,
  FolderScanIcon,
  KubernetesIcon,
  PlugIcon,
  PulseIcon,
  SearchIcon,
} from "@/components/shared/Icons";
import { Skeleton } from "@/components/shared/EmptyState";
import { useToast } from "@/components/shared/Toast";
import {
  cn,
  driftKindLabel,
  extractErrorMessage,
  formatCompact,
  formatErrorRate,
  formatLatency,
  getNodeColor,
  normalizeNodeKind,
} from "@/lib/utils";

function auditToActivity(ev: AuditEvent): ActivityItem {
  const actionLower = ev.action.toLowerCase();
  const severity: ActivityItem["severity"] =
    actionLower.includes("force") || actionLower.includes("block") || actionLower.includes("delete")
      ? "danger"
      : actionLower.includes("proposal") || actionLower.includes("changeset") || actionLower.includes("withdraw")
        ? "warning"
        : "info";

  const actorType: ActivityItem["actorType"] =
    ev.actor_type === "agent" ? "agent" : ev.actor_type === "system" ? "system" : "human";

  const entityLabel =
    (typeof ev.payload?.service_name === "string" && ev.payload.service_name) ||
    (typeof ev.payload?.title === "string" && ev.payload.title) ||
    (typeof ev.payload?.name === "string" && ev.payload.name) ||
    `${ev.entity_type}:${ev.entity_id.slice(0, 8)}`;

  return {
    id: ev.id,
    action: ev.action.replace(/[._]/g, " "),
    entity: entityLabel,
    entityType: ev.entity_type,
    actor: ev.actor || "system",
    actorType,
    timestamp: ev.occurred_at,
    severity,
  };
}

export function OverviewPage() {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const [teamFilter, setTeamFilter] = useState("");
  const [searchQuery, setSearchQuery] = useState("");
  const [selectedNode, setSelectedNode] = useState<GraphNode | null>(null);

  const quickDockerMut = useMutation({
    mutationFn: () => api.discoverDocker(true),
    onSuccess: (res) => {
      qc.invalidateQueries({ queryKey: ["topology"] });
      qc.invalidateQueries({ queryKey: ["services"] });
      qc.invalidateQueries({ queryKey: ["stats"] });
      if ((res.nodes?.length ?? 0) === 0) {
        toast.info(
          "No running Docker containers found",
          res.warnings?.[0] || "Start containers locally or open Discover to inspect another source.",
        );
      } else {
        toast.success(
          "Docker topology mapped",
          `Discovered ${res.nodes.length} node(s) and ${res.edges?.length ?? 0} connection(s).`,
        );
      }
    },
    onError: (err) => {
      toast.error("Docker discovery unavailable", extractErrorMessage(err));
      navigate("/discovery#docker");
    },
  });

  const { data: teamsData } = useQuery({
    queryKey: ["teams"],
    queryFn: api.listTeams,
  });

  const { data: statsData } = useQuery({
    queryKey: ["stats"],
    queryFn: api.stats,
    retry: false,
  });

  const { data: topoData, isLoading: topoLoading } = useQuery({
    queryKey: ["topology", teamFilter],
    queryFn: () => api.topology(teamFilter ? { team_id: teamFilter } : undefined),
  });

  const { data: csData } = useQuery({
    queryKey: ["changesets"],
    queryFn: () => api.listChangeSets({ limit: 50 }),
  });

  const { data: driftData } = useQuery({
    queryKey: ["drift"],
    queryFn: () => api.drift(),
  });

  const { data: auditData } = useQuery({
    queryKey: ["audit", "overview"],
    queryFn: () => api.listAudit({ limit: 15 }),
  });

  const { data: selectedDetail } = useQuery({
    queryKey: ["service", selectedNode?.id],
    queryFn: () => api.getService(selectedNode!.id),
    enabled: Boolean(selectedNode?.id),
  });

  const teams = teamsData?.teams ?? [];
  const graph = topoData ?? { nodes: [], edges: [] };
  const allChangeSets = csData?.changesets ?? [];
  const pendingChangeSets = allChangeSets.filter((c) => c.status === "pending");
  const driftFindings = driftData?.findings ?? [];

  // Prefer GET /api/v1/stats when available, smoothly fallback to derived metrics
  const kpis = useMemo(() => {
    const derivedCalls = graph.nodes.reduce((sum, n) => sum + (n.observed_calls || 0), 0);
    const derivedInterfaces = graph.nodes.reduce((sum, n) => sum + (n.interface_count || 0), 0);
    return {
      services: statsData?.services ?? graph.nodes.length,
      activeContracts: statsData?.contracts ?? derivedInterfaces,
      pendingChangeSets: statsData?.pending_changesets ?? pendingChangeSets.length,
      driftAlerts: statsData?.drift_findings ?? driftFindings.length,
      observedCalls: statsData?.observed_calls ?? derivedCalls,
    };
  }, [statsData, graph.nodes, pendingChangeSets.length, driftFindings.length]);

  const activityItems = useMemo(
    () => (auditData?.events ?? []).slice(0, 8).map(auditToActivity),
    [auditData],
  );

  return (
    <div className="space-y-5 animate-enter">
      {/* KPI Row */}
      <div className="stagger grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
        <StatCard label="Services" value={kpis.services} href="/services" />
        <StatCard
          label="Active Contracts"
          value={kpis.activeContracts}
          sublabel="governed"
          href="/services"
        />
        <StatCard
          label="Pending ChangeSets"
          value={kpis.pendingChangeSets}
          alert={kpis.pendingChangeSets > 0}
          sublabel={kpis.pendingChangeSets > 0 ? "awaiting ack" : "all clear"}
          href="/changesets"
        />
        <StatCard
          label="Drift Alerts"
          value={kpis.driftAlerts}
          warn={kpis.driftAlerts > 0}
          sublabel={kpis.driftAlerts > 0 ? "contract vs live" : "in sync"}
          href="/drift"
        />
        <StatCard
          label="Observed Calls"
          value={formatCompact(kpis.observedCalls)}
          sublabel="via OTLP"
          href="/discovery"
        />
      </div>

      {/* Main Split: Topology Graph + Right Intelligence Rail */}
      <div className="grid gap-5 xl:grid-cols-[minmax(0,1fr)_350px]">
        {/* Left: Service Topology Canvas */}
        <div className="flex min-w-0 flex-col gap-3">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <h1 className="text-sm font-semibold text-t1">Service Topology</h1>
              <p className="text-xs text-t3">
                Live OTLP dependency graph &amp; declared service contracts. Click any service to inspect.
              </p>
            </div>

            <div className="flex flex-wrap items-center gap-2">
              <div className="relative">
                <SearchIcon className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-t3" />
                <input
                  type="text"
                  value={searchQuery}
                  onChange={(e) => setSearchQuery(e.target.value)}
                  placeholder="Highlight service..."
                  className="w-44 rounded-md border border-line bg-bg-raised py-1.5 pl-8 pr-2.5 text-xs text-t1 placeholder:text-t3 focus:border-line-strong"
                />
              </div>

              <select
                value={teamFilter}
                onChange={(e) => setTeamFilter(e.target.value)}
                className="rounded-md border border-line bg-bg-raised px-2.5 py-1.5 text-xs text-t2 focus:border-line-strong"
              >
                <option value="">All Teams</option>
                {teams.map((t) => (
                  <option key={t.id} value={t.id}>
                    {t.name}
                  </option>
                ))}
              </select>
            </div>
          </div>

          <div className="relative">
            {topoLoading ? (
              <Skeleton className="h-[540px] w-full rounded-xl border border-line" />
            ) : (
              <ServiceTopologyGraph
                graph={graph}
                selectedNodeId={selectedNode?.id ?? null}
                highlightQuery={searchQuery}
                onSelectNode={(node) => setSelectedNode(node)}
                height={540}
                emptyState={
                  !teamFilter ? (
                    <div className="w-full max-w-xl rounded-2xl border border-line-strong bg-bg-raised/95 p-6 shadow-2xl backdrop-blur-md">
                      <div className="flex items-center gap-2.5">
                        <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-accent/30 bg-accent-dim text-accent">
                          <PlugIcon className="h-4 w-4" />
                        </span>
                        <div>
                          <h2 className="text-sm font-semibold text-t1">
                            Plug Tessera Into Your Stack
                          </h2>
                          <p className="text-xs text-t3">
                            No teams or YAML required — point at a repo, running containers, K8s, or OTLP to see who talks to what and what they need.
                          </p>
                        </div>
                      </div>

                      <div className="mt-4 grid gap-2.5 sm:grid-cols-2">
                        <Link
                          to="/discovery#repo"
                          className="group flex items-start gap-3 rounded-xl border border-line bg-bg p-3.5 transition-colors hover:border-accent/45 hover:bg-bg-hover/60"
                        >
                          <span className="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-accent/25 bg-accent-dim text-accent">
                            <FolderScanIcon className="h-3.5 w-3.5" />
                          </span>
                          <div className="min-w-0">
                            <p className="text-xs font-semibold text-t1 group-hover:text-accent">
                              Scan a Repo / Folder
                            </p>
                            <p className="mt-0.5 text-[11px] text-t3">
                              Extract routes, DBs, queues, env vars &amp; git maintainers
                            </p>
                          </div>
                        </Link>

                        <button
                          type="button"
                          disabled={quickDockerMut.isPending}
                          onClick={() => quickDockerMut.mutate()}
                          className="group flex items-start gap-3 rounded-xl border border-line bg-bg p-3.5 text-left transition-colors hover:border-[#818cf8]/50 hover:bg-bg-hover/60 disabled:opacity-60"
                        >
                          <span className="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-[#818cf8]/30 bg-[#818cf8]/10 text-[#818cf8]">
                            <DockerIcon className="h-3.5 w-3.5" />
                          </span>
                          <div className="min-w-0">
                            <p className="text-xs font-semibold text-t1 group-hover:text-[#a5b4fc]">
                              {quickDockerMut.isPending ? "Scanning Docker..." : "Discover Docker"}
                            </p>
                            <p className="mt-0.5 text-[11px] text-t3">
                              Inspect running containers, caches &amp; env links
                            </p>
                          </div>
                        </button>

                        <Link
                          to="/discovery#k8s"
                          className="group flex items-start gap-3 rounded-xl border border-line bg-bg p-3.5 transition-colors hover:border-amber/45 hover:bg-bg-hover/60"
                        >
                          <span className="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-amber/30 bg-amber-dim text-amber">
                            <KubernetesIcon className="h-3.5 w-3.5" />
                          </span>
                          <div className="min-w-0">
                            <p className="text-xs font-semibold text-t1 group-hover:text-amber">
                              Discover Kubernetes
                            </p>
                            <p className="mt-0.5 text-[11px] text-t3">
                              Map Deployments, StatefulSets &amp; cluster service links
                            </p>
                          </div>
                        </Link>

                        <Link
                          to="/discovery#otlp"
                          className="group flex items-start gap-3 rounded-xl border border-line bg-bg p-3.5 transition-colors hover:border-[#f472b6]/45 hover:bg-bg-hover/60"
                        >
                          <span className="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-[#f472b6]/30 bg-[#f472b6]/10 text-[#f472b6]">
                            <PulseIcon className="h-3.5 w-3.5" />
                          </span>
                          <div className="min-w-0">
                            <p className="text-xs font-semibold text-t1 group-hover:text-[#f9a8d4]">
                              Send OTLP Trace
                            </p>
                            <p className="mt-0.5 text-[11px] text-t3">
                              Point OTEL_EXPORTER_OTLP_ENDPOINT or simulate live calls
                            </p>
                          </div>
                        </Link>
                      </div>
                    </div>
                  ) : undefined
                }
              />
            )}

            {/* Node Click Slide-Over Drawer */}
            {selectedNode && (() => {
              const needs = selectedDetail?.service?.runtime_needs;
              const maintainers =
                (needs?.inferred_owners?.length ? needs.inferred_owners : selectedNode.inferred_owners) ?? [];
              const computedNeedsCount =
                selectedNode.needs_count ??
                (needs
                  ? (needs.databases?.length ?? 0) +
                    (needs.queues?.length ?? 0) +
                    (needs.external_apis?.length ?? 0) +
                    (needs.env_vars?.length ?? 0)
                  : 0);
              const nodeKind = normalizeNodeKind(selectedNode.kind);
              const nodeLang = selectedNode.language || selectedDetail?.service?.language;

              return (
                <div className="absolute bottom-3 right-3 top-14 z-20 flex w-[21.5rem] max-w-[calc(100%-1.5rem)] flex-col overflow-hidden rounded-xl border border-line-strong bg-bg-raised/95 shadow-2xl backdrop-blur-md animate-enter">
                  <div className="flex items-start justify-between gap-2 border-b border-line px-4 py-3">
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <span
                          className="h-2.5 w-2.5 shrink-0 rounded-full"
                          style={{ backgroundColor: getNodeColor(selectedNode) }}
                        />
                        <h3 className="truncate font-mono text-xs font-semibold text-t1">
                          {selectedNode.name}
                        </h3>
                      </div>
                      <p className="mt-0.5 truncate text-[11px] text-t3">
                        {selectedNode.team_name
                          ? `${selectedNode.team_name} · ${selectedNode.environment}`
                          : maintainers.length > 0
                            ? `${maintainers.slice(0, 2).join(", ")} · ${selectedNode.environment}`
                            : selectedNode.environment}
                      </p>
                    </div>
                    <button
                      type="button"
                      onClick={() => setSelectedNode(null)}
                      className="rounded p-1 text-t3 hover:bg-bg-hover hover:text-t1"
                      aria-label="Close service drawer"
                    >
                      <CloseIcon className="h-3.5 w-3.5" />
                    </button>
                  </div>

                  <div className="flex-1 space-y-3.5 overflow-y-auto p-4">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <NodeKindBadge kind={nodeKind} />
                      {nodeLang && <LanguageBadge language={nodeLang} />}
                      {nodeKind === "service" && <TierBadge tier={selectedNode.tier} />}
                      {(selectedNode.protocols ?? []).map((p) => (
                        <ProtocolBadge key={p} protocol={p} />
                      ))}
                    </div>

                    {selectedNode.has_pending_breaking && (
                      <Link
                        to="/changesets"
                        className="flex items-center justify-between rounded-lg border border-red/30 bg-red-dim px-3 py-2 text-xs text-red transition-colors hover:border-red/50"
                      >
                        <span className="font-medium">Pending breaking ChangeSet</span>
                        <ArrowRightIcon className="h-3.5 w-3.5" />
                      </Link>
                    )}

                    <div className="grid grid-cols-4 gap-1.5 rounded-lg border border-line bg-bg p-2.5 font-mono">
                      <div>
                        <p className="text-[8.5px] uppercase text-t3">Exposes</p>
                        <p className="text-xs font-semibold text-t1">
                          {selectedNode.operation_count || needs?.exposed_routes?.length || 0}
                        </p>
                      </div>
                      <div>
                        <p className="text-[8.5px] uppercase text-t3">Needs</p>
                        <p className="text-xs font-semibold text-accent">
                          {computedNeedsCount}
                        </p>
                      </div>
                      <div>
                        <p className="text-[8.5px] uppercase text-t3">Calls</p>
                        <p className="text-xs font-semibold text-t1">
                          {formatCompact(selectedNode.observed_calls)}
                        </p>
                      </div>
                      <div>
                        <p className="text-[8.5px] uppercase text-t3">Errors</p>
                        <p
                          className={cn(
                            "text-xs font-semibold",
                            selectedNode.observed_errors > 0 ? "text-amber" : "text-green",
                          )}
                        >
                          {formatErrorRate(selectedNode.observed_errors, selectedNode.observed_calls)}
                        </p>
                      </div>
                    </div>

                    {selectedDetail?.service?.description && (
                      <p className="text-xs leading-relaxed text-t2">
                        {selectedDetail.service.description}
                      </p>
                    )}

                    {/* Inferred Contributors / Ownership */}
                    {maintainers.length > 0 && (
                      <div>
                        <p className="mb-1.5 font-mono text-[10px] uppercase tracking-wider text-t3">
                          Inferred Maintainers
                        </p>
                        <div className="flex flex-wrap gap-1">
                          {maintainers.slice(0, 5).map((m) => (
                            <span
                              key={m}
                              className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] text-t2"
                            >
                              {m}
                            </span>
                          ))}
                        </div>
                      </div>
                    )}

                    {/* Runtime Needs quick preview */}
                    {needs &&
                      ((needs.databases?.length ?? 0) > 0 ||
                        (needs.queues?.length ?? 0) > 0 ||
                        (needs.external_apis?.length ?? 0) > 0 ||
                        (needs.env_vars?.length ?? 0) > 0) && (
                        <div>
                          <p className="mb-1.5 font-mono text-[10px] uppercase tracking-wider text-t3">
                            What It Needs
                          </p>
                          <div className="flex flex-wrap gap-1">
                            {(needs.databases ?? []).map((db) => (
                              <span
                                key={`db-${db}`}
                                className="rounded border border-[#818cf8]/35 bg-[#818cf8]/10 px-1.5 py-0.5 font-mono text-[10px] text-[#a5b4fc]"
                              >
                                {db}
                              </span>
                            ))}
                            {(needs.queues ?? []).map((q) => (
                              <span
                                key={`q-${q}`}
                                className="rounded border border-amber/35 bg-amber-dim px-1.5 py-0.5 font-mono text-[10px] text-amber"
                              >
                                {q}
                              </span>
                            ))}
                            {(needs.external_apis ?? []).map((ext) => (
                              <span
                                key={`ext-${ext}`}
                                className="rounded border border-[#f472b6]/35 bg-[#f472b6]/10 px-1.5 py-0.5 font-mono text-[10px] text-[#f9a8d4]"
                              >
                                {ext}
                              </span>
                            ))}
                            {(needs.env_vars?.length ?? 0) > 0 && (
                              <span className="rounded border border-line bg-bg px-1.5 py-0.5 font-mono text-[10px] text-t3">
                                +{needs.env_vars!.length} env var{needs.env_vars!.length === 1 ? "" : "s"}
                              </span>
                            )}
                          </div>
                        </div>
                      )}

                    {/* Active Interfaces */}
                    <div>
                      <p className="mb-1.5 font-mono text-[10px] uppercase tracking-wider text-t3">
                        Exposes ({selectedDetail?.interfaces?.length ?? selectedNode.interface_count})
                      </p>
                      {selectedDetail?.interfaces?.length ? (
                        <div className="space-y-1.5">
                          {selectedDetail.interfaces.map((iface) => (
                            <div
                              key={iface.id}
                              className="flex items-center justify-between rounded-md border border-line bg-bg px-2.5 py-1.5"
                            >
                              <span className="truncate font-mono text-[11px] text-t1">
                                {iface.name}
                              </span>
                              <span className="font-mono text-[10px] text-accent">
                                {iface.active_contract ? `v${iface.active_contract.version}` : "draft"}
                              </span>
                            </div>
                          ))}
                        </div>
                      ) : (needs?.exposed_routes?.length ?? 0) > 0 ? (
                        <div className="space-y-1">
                          {needs!.exposed_routes!.slice(0, 4).map((r) => (
                            <div
                              key={r}
                              className="truncate rounded bg-bg px-2 py-1 font-mono text-[10.5px] text-t2"
                            >
                              {r}
                            </div>
                          ))}
                        </div>
                      ) : (
                        <p className="text-[11px] text-t3">No published contracts yet.</p>
                      )}
                    </div>

                    {/* Top Observed Operations */}
                    {(selectedDetail?.observed_operations?.length ?? 0) > 0 && (
                      <div>
                        <p className="mb-1.5 font-mono text-[10px] uppercase tracking-wider text-t3">
                          Top Observed Traffic
                        </p>
                        <div className="space-y-1">
                          {selectedDetail!.observed_operations.slice(0, 4).map((op) => (
                            <div
                              key={op.operation_key}
                              className="flex items-center justify-between gap-2 rounded bg-bg px-2 py-1 font-mono text-[10.5px]"
                            >
                              <span className="truncate text-t2">{op.operation_key}</span>
                              <span className="shrink-0 text-t3">
                                {formatCompact(op.call_count)} &middot; {formatLatency(op.latency_p99_ms)}
                              </span>
                            </div>
                          ))}
                        </div>
                      </div>
                    )}
                  </div>

                  <div className="border-t border-line p-3">
                    <Link
                      to={`/services/${selectedNode.id}`}
                      className="flex w-full items-center justify-center gap-1.5 rounded-md bg-accent px-3 py-2 text-xs font-semibold text-bg transition-opacity hover:opacity-90"
                    >
                      <span>Open Full Detail &amp; Needs</span>
                      <ArrowRightIcon className="h-3.5 w-3.5" />
                    </Link>
                  </div>
                </div>
              );
            })()}
          </div>
        </div>

        {/* Right Column: Pending ChangeSets, Drift Highlights, Live Activity Feed */}
        <div className="flex flex-col gap-4">
          {/* Pending ChangeSets */}
          <section className="rounded-xl border border-line bg-bg-raised p-4">
            <div className="mb-3 flex items-center justify-between">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-t2">
                Pending ChangeSets
              </h2>
              <Link to="/changesets" className="font-mono text-[11px] text-accent hover:underline">
                View all
              </Link>
            </div>

            {pendingChangeSets.length === 0 ? (
              <p className="py-4 text-center text-xs text-t3">
                No breaking ChangeSets awaiting approval.
              </p>
            ) : (
              <div className="space-y-2.5">
                {pendingChangeSets.slice(0, 4).map((cs) => {
                  const totalAffected = cs.affected_services?.length ?? 0;
                  const breakingCount = (cs.changes ?? []).reduce(
                    (acc, c) => acc + (c.diff?.breaking_count ?? 0),
                    0,
                  );
                  return (
                    <Link
                      key={cs.id}
                      to={`/changesets/${cs.id}`}
                      className="block rounded-lg border border-line bg-bg p-3 transition-colors hover:border-line-strong"
                    >
                      <div className="flex items-start justify-between gap-2">
                        <p className="line-clamp-1 text-xs font-medium text-t1">{cs.title}</p>
                        <StatusBadge status={cs.status} className="shrink-0" />
                      </div>
                      <div className="mt-1.5 flex items-center justify-between font-mono text-[10.5px] text-t3">
                        <span className="truncate text-accent">{cs.service_name}</span>
                        <span className="text-red">{breakingCount} breaking</span>
                      </div>
                      <div className="mt-2">
                        <div className="flex items-center justify-between font-mono text-[10px] text-t3">
                          <span>{totalAffected} affected consumer(s)</span>
                          <span>Review &rarr;</span>
                        </div>
                        <div className="mt-1 h-1 w-full overflow-hidden rounded-full bg-bg-surface">
                          <div className="h-full w-1/3 rounded-full bg-amber" />
                        </div>
                      </div>
                    </Link>
                  );
                })}
              </div>
            )}
          </section>

          {/* Drift Highlights */}
          <section className="rounded-xl border border-line bg-bg-raised p-4">
            <div className="mb-3 flex items-center justify-between">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-t2">
                Drift Highlights
              </h2>
              <Link to="/drift" className="font-mono text-[11px] text-accent hover:underline">
                View all ({driftFindings.length})
              </Link>
            </div>

            {driftFindings.length === 0 ? (
              <p className="py-4 text-center text-xs text-t3">
                All observed traffic matches published contracts.
              </p>
            ) : (
              <div className="space-y-2">
                {driftFindings.slice(0, 4).map((f, i) => (
                  <Link
                    key={`${f.kind}-${f.service_id}-${f.operation_key}-${i}`}
                    to={`/services/${f.service_id}`}
                    className="block rounded-lg border border-line bg-bg p-2.5 transition-colors hover:border-line-strong"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono text-[10px] uppercase tracking-wider text-amber">
                        {driftKindLabel(f.kind)}
                      </span>
                      <SeverityBadge severity={f.severity} />
                    </div>
                    <p className="mt-1 truncate font-mono text-[11.5px] text-t1">
                      {f.service_name}
                      {f.operation_key ? ` · ${f.operation_key}` : ""}
                    </p>
                    <p className="mt-0.5 line-clamp-2 text-[11px] text-t3">{f.message}</p>
                  </Link>
                ))}
              </div>
            )}
          </section>

          {/* Live Activity Feed */}
          <section className="rounded-xl border border-line bg-bg-raised p-4">
            <div className="mb-3 flex items-center justify-between">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-t2">
                Live Activity
              </h2>
              <Link to="/audit" className="font-mono text-[11px] text-accent hover:underline">
                Audit log
              </Link>
            </div>
            <ActivityFeed items={activityItems} />
          </section>
        </div>
      </div>
    </div>
  );
}
