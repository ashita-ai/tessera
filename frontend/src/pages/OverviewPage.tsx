import { useMemo, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type AuditEvent, type ChangeSet } from "@/lib/api";
import { ApiMap } from "@/components/graph/ApiMap";
import { ReviewPrompt } from "@/components/diff/ReviewPrompt";
import { usePendingReviews } from "@/lib/useChangeSets";
import { participantReviewPath, pendingReviewsPath } from "@/lib/reviewSearch";
import { StatCard } from "@/components/shared/StatCard";
import { ActivityFeed, type ActivityItem } from "@/components/shared/ActivityFeed";
import { operationPreview, topologySource } from "@/components/graph/topologyLayout";
import { useTopologyView } from "@/components/graph/useTopologyView";
import { cachedHealthQuery, emptyScanHint, exploreNavigation, overviewCounts, serviceContext } from "@/lib/explore";
import { buildNodeImpactIndex, describeExposedSurface, summarizeTopologyImpact } from "@/lib/impactSummary";
import { traceRefreshIntervals } from "@/lib/traceSetup";
import { ExploreGroupCard } from "@/components/graph/ExploreGroupCard";
import { ExploreSummary } from "@/components/graph/ExploreSummary";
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
import { EmptyState, Skeleton } from "@/components/shared/EmptyState";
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

function PendingReview({ review }: { review: ChangeSet }) {
  // A queue entry carries the originally assessed impact. Reload the decision
  // before naming a reviewer, since a response or new baseline can change it.
  const { data, error } = useQuery({
    queryKey: ["changeset", review.id],
    queryFn: () => api.getChangeSet(review.id),
    refetchOnMount: "always",
    refetchOnWindowFocus: "always",
    refetchInterval: (q) => q.state.data?.changeset.status === "pending" ? 15_000 : false,
  });
  const href = `/changesets/${encodeURIComponent(review.id)}`;
  if (error || (data && !data.next_action)) {
    return <Link to={href} className="block rounded-xl border border-line bg-bg-raised p-4 text-sm text-accent">
      {error ? "Could not verify the latest decision. " : ""}Open review · {review.title} &rarr;
    </Link>;
  }
  return data?.next_action ? <ReviewPrompt action={data.next_action} href={href} /> : <Skeleton className="h-24" />;
}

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
    (typeof ev.payload?.service === "string" && ev.payload.service) ||
    (typeof ev.payload?.repo_name === "string" && ev.payload.repo_name) ||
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
  const [watchTraces, setWatchTraces] = useState(false);
  const [teamFilter, setTeamFilter] = useState("");
  const [searchQuery, setSearchQuery] = useState("");
  const [selectedId, setSelectedId] = useState<string>();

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

  const { data: health, isPending: healthPending } = useQuery(cachedHealthQuery);
  const explore = health?.explore;
  const [params] = useSearchParams();
  const hasApiMap = explore && explore.source !== "kubernetes";
  const showApiMap = hasApiMap && params.get("view") === "api";
  const scanLabel = explore?.source === "kubernetes" ? "Manifest scan"
    : explore?.source === "workspace" ? "Workspace scan" : "Code scan";
  const linkHint = explore?.source === "workspace" ? "Caller → provider · Links may come from bundled specs."
    : explore ? "Caller → provider · Counts show traced calls." : "";
  const onboarding = !healthPending && !explore;

  const { data: teamsData } = useQuery({
    queryKey: ["teams"],
    queryFn: api.listTeams,
  });

  const { traceRefresh, statsRefresh } = traceRefreshIntervals(Boolean(explore), watchTraces, teamFilter);
  const { data: statsData } = useQuery({
    queryKey: ["stats"],
    queryFn: api.stats,
    retry: false,
    refetchInterval: statsRefresh,
  });

  const { data: topoData, isLoading: topoLoading, error: topoError, refetch: refetchTopology } = useQuery({
    queryKey: ["topology", teamFilter],
    refetchInterval: traceRefresh,
    queryFn: () => api.topology(teamFilter ? { team_id: teamFilter } : undefined),
  });

  const graph = topoData ?? { nodes: [], edges: [] };
  const view = useTopologyView(graph, selectedId);
  const selectedNode = view.nodes.find((node) => node.id === selectedId);
  const preview = selectedNode && operationPreview(view.edges, selectedNode.id, searchQuery);
  const { queue, reviews: selectedReviews, partial, error: reviewError } = usePendingReviews(selectedNode?.id);
  const { changesets: pendingChangeSets, data: csData, error: csError } = queue;

  const { data: driftData, error: driftError } = useQuery({
    queryKey: ["drift"],
    refetchInterval: traceRefresh,
    queryFn: () => api.drift(),
  });

  const { data: auditData, error: auditError } = useQuery({
    queryKey: ["audit", "overview"],
    queryFn: () => api.listAudit({ limit: 15 }),
  });

  const { data: selectedDetail, error: detailError, isPending: detailPending } = useQuery({
    queryKey: ["service", selectedNode?.id],
    refetchInterval: traceRefresh,
    queryFn: () => api.getService(selectedNode!.id),
    enabled: Boolean(selectedNode?.id),
  });

  const teams = teamsData?.teams ?? [];
  const navigation = useMemo(
    () => explore && topoData && !topoError ? exploreNavigation(topoData, explore.source) : undefined,
    [explore, topoData, topoError],
  );
  const largeMap = graph.nodes.length > 15;
  const emptyPreview = explore && topoData && !teamFilter && !topoError && !graph.nodes.length;
  const singleReview = !partial && pendingChangeSets.length === 1 ? pendingChangeSets[0] : undefined;
  const firstService = graph.nodes.find((node) => normalizeNodeKind(node.kind) === "service");
  const driftFindings = driftData?.findings ?? [];

  const kpis = overviewCounts({
    stats: statsData,
    nodes: graph.nodes,
    traffic: navigation?.traffic,
    teamFilter,
    drift: driftData,
    pendingCount: pendingChangeSets.length,
  });

  const nodeImpactIndex = useMemo(
    () => buildNodeImpactIndex(graph.nodes, graph.edges),
    [graph.nodes, graph.edges],
  );
  const impactSummary = useMemo(
    () => summarizeTopologyImpact(graph.nodes, graph.edges),
    [graph.nodes, graph.edges],
  );
  const hasRuntimeTraffic = impactSummary.hasRuntimeTraffic || kpis.serverRequests > 0;
  const topImpacted = impactSummary.topImpactedServices[0];

  const activityItems = useMemo(
    () => (auditData?.events ?? []).slice(0, 8).map(auditToActivity),
    [auditData],
  );

  const staticMetrics = (
    <div className="stagger grid grid-cols-2 gap-3 lg:grid-cols-4">
      <StatCard
        label="Services"
        value={topoData ? impactSummary.serviceCount : kpis.services}
        sublabel={
          impactSummary.infraCount > 0
            ? `+${impactSummary.infraCount} infra/external`
            : undefined
        }
        href="/services"
      />
      <StatCard
        label="Operation Links"
        value={formatCompact(impactSummary.exactOpLinks + impactSummary.wildcardLinks)}
        sublabel={
          impactSummary.wildcardLinks > 0
            ? `${impactSummary.exactOpLinks} exact · ${impactSummary.wildcardLinks} wildcard`
            : impactSummary.exactOpLinks > 0
              ? `${impactSummary.exactOpLinks} exact`
              : "none mapped"
        }
        href="/services"
      />
      <StatCard
        label="Exposed Ops"
        value={formatCompact(impactSummary.totalExposedOps)}
        sublabel={
          [
            typeof kpis.activeContracts === "number" && kpis.activeContracts > 0
              ? `${kpis.activeContracts} ${kpis.activeContracts === 1 ? "contract" : "contracts"}`
              : "",
            impactSummary.totalWorkflows > 0
              ? `${impactSummary.totalWorkflows} ${impactSummary.totalWorkflows === 1 ? "workflow" : "workflows"}`
              : "",
            impactSummary.totalTopics > 0
              ? `${impactSummary.totalTopics} ${impactSummary.totalTopics === 1 ? "topic" : "topics"}`
              : "",
          ]
            .filter(Boolean)
            .join(" · ") || "contracts & routes"
        }
        href="/contracts"
      />
      {pendingChangeSets.length > 0 ? (
        <StatCard
          label="Pending Reviews"
          value={kpis.pendingChangeSets}
          alert
          sublabel={singleReview ? `Review ${singleReview.service_name} →` : "Review queue →"}
          href={singleReview ? `/changesets/${singleReview.id}` : "/changesets?status=pending"}
        />
      ) : topImpacted ? (
        <StatCard
          label="Highest Impact"
          value={topImpacted.node.name}
          valueClassName="font-mono text-base sm:text-lg truncate"
          sublabel={`${topImpacted.consumerCount} ${topImpacted.consumerCount === 1 ? "caller" : "callers"}${
            topImpacted.incomingOpCount > 0 ? ` · ${topImpacted.incomingOpCount} op links` : ""
          }`}
          onClick={() => setSelectedId(topImpacted.node.id)}
        />
      ) : (
        <StatCard
          label="Highest Impact"
          value="—"
          sublabel="No callers mapped"
          href="/services"
        />
      )}
    </div>
  );

  const metrics = (
    <div className="stagger grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
      <StatCard label={explore ? "Nodes" : "Services"} value={kpis.services} href="/services" />
      <StatCard
        label={explore && explore.source !== "kubernetes" ? "Scanned contracts" : "Active Contracts"}
        value={explore && explore.source !== "kubernetes" ? explore.contracts : kpis.activeContracts}
        href={explore && explore.source !== "kubernetes" ? "/contracts" : "/services"}
      />
      <StatCard
        label="Pending ChangeSets"
        value={kpis.pendingChangeSets}
        alert={kpis.pendingChangeSets > 0}
        sublabel={singleReview ? `Review ${singleReview.service_name} →` : kpis.pendingChangeSets > 0 ? "Review queue →" : undefined}
        href={singleReview ? `/changesets/${singleReview.id}` : "/changesets?status=pending"}
      />
      <StatCard
        label="Drift Alerts"
        value={kpis.driftAlerts}
        warn={kpis.driftAlerts > 0}
        sublabel={kpis.driftAlerts > 0 ? "contract vs live" : undefined}
        href="/drift"
      />
      <StatCard
        label="Server Requests"
        value={formatCompact(kpis.serverRequests)}
        sublabel="via OTLP"
        href="/discovery#otlp"
      />
    </div>
  );

  const activeMetrics = !explore && !hasRuntimeTraffic ? staticMetrics : metrics;

  return (
    <div className="space-y-5 animate-enter">
      {hasApiMap && (
        <nav aria-label="Map view" className="flex flex-wrap items-center gap-1 text-sm font-medium">
          {([["Service map", "/", !showApiMap], ["API map", "/?view=api", showApiMap]] as const).map(([name, href, active]) => (
            <Link key={name} to={href} aria-current={active ? "page" : undefined}
              className={cn("rounded-lg px-3 py-2", active ? "bg-accent-dim text-accent" : "text-t2 hover:bg-bg-hover")}>
              {name}
            </Link>
          ))}
          <Link className="ml-auto px-2 py-2 text-xs text-accent hover:underline" to="/contracts">Contracts →</Link>
        </nav>
      )}
      {showApiMap ? <ApiMap key={explore.session_id} /> : <>
      {explore && <ExploreSummary graph={topoError ? undefined : topoData} session={explore} navigation={navigation} onWatch={setWatchTraces} />}
      {onboarding && topoData && !teamFilter && graph.nodes.length === 0 && !topoError && (
        <section className="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-accent/30 bg-accent-dim p-5">
          <div>
            <h1 className="text-base font-semibold text-t1">Find your first breaking change</h1>
            <p className="mt-1 max-w-xl text-xs leading-relaxed text-t2">
              Compare two sample contracts without saving anything. To see which services would break,
              run <code className="text-accent">tessera demo --addr 127.0.0.1:9441</code> in a terminal and open{" "}
              <a className="text-accent underline" href="http://127.0.0.1:9441" target="_blank" rel="noreferrer">the temporary demo</a>.
            </p>
          </div>
          <Link to="/diff" className="rounded-md bg-accent px-4 py-2 text-xs font-semibold text-bg hover:opacity-90">
            Try a sample diff &rarr;
          </Link>
        </section>
      )}

      {onboarding && firstService && !teamFilter && !topoError && kpis.activeContracts === 0 && !kpis.pendingChangeSets && (
        <section className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-accent/30 bg-accent-dim p-4">
          <div>
            <h2 className="text-sm font-semibold text-t1">Give your map a contract to check</h2>
            <p className="mt-1 max-w-xl text-xs leading-relaxed text-t2">
              Open a service and publish its OpenAPI, gRPC or GraphQL definition. Tessera uses that first
              version to detect breaking changes in later revisions.
            </p>
          </div>
          <Link
            to={graph.nodes.length === 1 ? `/services/${firstService.id}` : "/services"}
            className="rounded-md bg-accent px-3 py-2 text-xs font-semibold text-bg hover:opacity-90"
          >
            {graph.nodes.length === 1 ? `Open ${firstService.name}` : "Choose a service"} &rarr;
          </Link>
        </section>
      )}

      {singleReview && <PendingReview review={singleReview} />}
      {!explore && !singleReview && activeMetrics}

      {/* Main Split: Topology Graph + Right Intelligence Rail */}
      <div className={cn("grid gap-5", !largeMap && "xl:grid-cols-[minmax(0,1fr)_350px]")}>
        {/* Left: Service Topology Canvas */}
        <div className="flex min-w-0 flex-col gap-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="min-w-48 flex-1">
              <h1 className="text-base font-semibold text-t1">Service Topology</h1>
              {!emptyPreview && (
                <p className="text-xs text-t3">
                  {topoData && (!explore || graph.edges.length > 0) && (
                    <span className="font-medium text-t2">{topologySource(graph.nodes, graph.edges, scanLabel)}{(!graph.edges.length || linkHint) && " · "}</span>
                  )}
                  {graph.edges.length > 0 ? linkHint : "Select a node to inspect it."}
                </p>
              )}
            </div>

            <div className={cn("flex flex-wrap items-center gap-2", emptyPreview && "hidden")}>
              <div className="relative">
                <SearchIcon className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-t3" />
                <input
                  type="search"
                  value={searchQuery}
                  onChange={(e) => setSearchQuery(e.target.value)}
                  aria-label="Highlight service on map"
                  placeholder="Service or operation…"
                  className="w-48 rounded-md border border-line bg-bg-raised py-1.5 pl-8 pr-2.5 text-xs text-t1 placeholder:text-t3 focus:border-line-strong"
                />
              </div>

              <select
                value={teamFilter}
                aria-label="Filter topology by team"
                onChange={(e) => {
                  if (explore) {
                    // Other team views have not been watching incoming traces.
                    void qc.invalidateQueries({ queryKey: ["topology", e.target.value] });
                    if (!teamFilter && (statsData?.services !== kpis.services || statsData?.observed_calls !== kpis.serverRequests)) {
                      void qc.invalidateQueries({ queryKey: ["stats"] });
                    }
                  }
                  setSelectedId(undefined);
                  setSearchQuery("");
                  view.reset();
                  setTeamFilter(e.target.value);
                }}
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
            ) : topoError ? (
              <EmptyState
                title="Topology unavailable"
                description={extractErrorMessage(topoError)}
                action={<button type="button" className="text-xs text-accent" onClick={() => refetchTopology()}>Retry</button>}
              />
            ) : emptyPreview ? (
              <EmptyState
                title="No nodes on this map"
                description={emptyScanHint(explore.source)}
              />
            ) : (
              <ServiceTopologyGraph
                graph={graph}
                view={view}
                scanLabel={scanLabel}
                includeEnvironment={!!health && !explore}
                key={teamFilter}
                selectedNodeId={selectedNode?.id}
                highlightQuery={searchQuery}
                onClearSearch={() => setSearchQuery("")}
                onSelectNode={(node) => setSelectedId(node?.id)}
                height={explore && graph.nodes.length <= 5 ? 340 : 540}
                emptyState={
                  onboarding && !teamFilter ? (
                    <div className="w-full max-w-xl rounded-2xl border border-line-strong bg-bg-raised/95 p-6 shadow-2xl backdrop-blur-md">
                      <div className="flex items-center gap-2.5">
                        <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-accent/30 bg-accent-dim text-accent">
                          <PlugIcon className="h-4 w-4" />
                        </span>
                        <div>
                          <h2 className="text-sm font-semibold text-t1">
                            Map your own services
                          </h2>
                          <p className="text-xs text-t3">
                            Start with a repository or add live traffic. You can set up teams later.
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
                              Connect an OpenTelemetry SDK or simulate live calls
                            </p>
                          </div>
                        </Link>
                      </div>
                    </div>
                  ) : undefined
                }
              />
            )}

            {/* Keep the inspector outside the map's drawing area. */}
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
              const nodeImpact = nodeImpactIndex.get(selectedNode.id);
              const consumers = nodeImpact?.consumers ?? [];
              const dependencies = nodeImpact?.dependencies ?? [];
              const exposedSurface = describeExposedSurface(selectedNode, needs?.exposed_routes);
              const interfaceCount = selectedDetail?.interfaces?.length ?? selectedNode.interface_count;
              const hasInferredSurface =
                exposedSurface.workflowCount > 0 ||
                exposedSurface.topicCount > 0 ||
                exposedSurface.codeRouteCount > 0 ||
                (needs?.exposed_routes?.length ?? 0) > 0;
              const exposesHeader = interfaceCount > 0
                ? `Exposes (${interfaceCount})`
                : hasInferredSurface
                  ? `Exposes (${exposedSurface.label})`
                  : "Exposes (0)";

              return (
                <div id="node-inspector" role="region" aria-label="Node details" tabIndex={-1}
                  className="mt-3 flex max-h-[70dvh] min-w-0 flex-col overflow-hidden rounded-xl border border-line-strong bg-bg-raised animate-enter [overflow-wrap:anywhere]">
                  <div className="flex items-start justify-between gap-2 border-b border-line px-4 py-3">
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <span
                          className="h-2.5 w-2.5 shrink-0 rounded-full"
                          style={{ backgroundColor: getNodeColor(selectedNode) }}
                        />
                        <h3 className="font-mono text-xs font-semibold text-t1">
                          {selectedNode.name}
                        </h3>
                      </div>
                      {!!selectedNode.service_aliases?.length && (
                        <p className="mt-1 text-[11px] text-t2">
                          Kubernetes Services <span className="font-mono">{selectedNode.service_aliases.join(", ")}</span>
                        </p>
                      )}
                      <p className="mt-0.5 truncate text-[11px] text-t3">
                        {[selectedNode.team_name || maintainers.slice(0, 2).join(", "),
                          serviceContext(health, selectedNode.environment)].filter(Boolean).join(" · ")}
                      </p>
                    </div>
                    <button
                      type="button"
                      onClick={() => setSelectedId(undefined)}
                      className="rounded p-1 text-t3 hover:bg-bg-hover hover:text-t1"
                      aria-label="Close service drawer"
                    >
                      <CloseIcon className="h-3.5 w-3.5" />
                    </button>
                  </div>

                  <div className="flex-1 space-y-3.5 overflow-y-auto p-4">
                    {preview && (
                      <Link to={preview.to} state={preview.state}
                        className="block space-y-1 rounded-lg border border-accent/25 bg-accent-dim p-3 text-xs hover:border-accent">
                        <span className="flex items-center justify-between gap-2 font-semibold text-accent">
                          View matching dependencies
                          <ArrowRightIcon className="h-3.5 w-3.5 shrink-0" />
                        </span>
                        {preview.links.slice(0, 3).map(({ caller, provider, operation }, index) => (
                          <span key={index} className="block text-[11px] text-t2">
                            {caller} → {provider} · <code className="text-t1">{operation}</code>
                          </span>
                        ))}
                        {preview.links.length > 3 && (
                          <span className="block text-[11px] text-t2">+{preview.links.length - 3} more on this map</span>
                        )}
                      </Link>
                    )}
                    <div className="flex flex-wrap items-center gap-1.5">
                      <NodeKindBadge kind={nodeKind} />
                      {nodeLang && <LanguageBadge language={nodeLang} />}
                      {nodeKind === "service" && <TierBadge tier={selectedNode.tier} />}
                      {(selectedNode.protocols ?? []).map((p) => (
                        <ProtocolBadge key={p} protocol={p} />
                      ))}
                    </div>

                    {(selectedNode.has_pending_breaking || selectedReviews.length > 0 || reviewError) && (
                      <Link
                        to={!partial && selectedReviews.length === 1
                          ? participantReviewPath(selectedReviews[0], selectedNode.id)
                          : pendingReviewsPath(selectedNode.id)}
                        className="flex items-center justify-between rounded-lg border border-red/30 bg-red-dim px-3 py-2 text-xs text-red transition-colors hover:border-red/50"
                      >
                        <span className="font-medium">{reviewError ? "Review lookup failed · View all pending reviews"
                          : partial || selectedReviews.length > 1 ? "View all pending reviews" : "Review pending changes"}</span>
                        <ArrowRightIcon className="h-3.5 w-3.5" />
                      </Link>
                    )}

                    {!hasRuntimeTraffic ? (
                      <div className="grid grid-cols-4 gap-1.5 rounded-lg border border-line bg-bg p-2.5 font-mono">
                        <div>
                          <p className="text-[8.5px] uppercase text-t3">Callers</p>
                          <p className={cn("text-xs font-semibold", (nodeImpact?.consumerCount ?? 0) > 0 ? "text-accent" : "text-t1")}>
                            {nodeImpact?.consumerCount ?? 0}
                          </p>
                        </div>
                        <div>
                          <p className="text-[8.5px] uppercase text-t3">Calls Out</p>
                          <p className="text-xs font-semibold text-t1">
                            {nodeImpact?.dependencyCount ?? 0}
                          </p>
                        </div>
                        <div>
                          <p className="text-[8.5px] uppercase text-t3">Exposed</p>
                          <p className="text-xs font-semibold text-t1">
                            {exposedSurface.totalExposedOps}
                          </p>
                        </div>
                        <div>
                          <p className="text-[8.5px] uppercase text-t3">Needs</p>
                          <p className="text-xs font-semibold text-accent">
                            {computedNeedsCount}
                          </p>
                        </div>
                      </div>
                    ) : (
                      <div className="grid grid-cols-4 gap-1.5 rounded-lg border border-line bg-bg p-2.5 font-mono">
                        <div>
                          <p className="text-[8.5px] uppercase text-t3">{explore ? "Operations" : "Exposes"}</p>
                          <p className="text-xs font-semibold text-t1">
                            {exposedSurface.totalExposedOps}
                          </p>
                        </div>
                        <div>
                          <p className="text-[8.5px] uppercase text-t3">Needs</p>
                          <p className="text-xs font-semibold text-accent">
                            {computedNeedsCount}
                          </p>
                        </div>
                        <div>
                          <p className="text-[8.5px] uppercase text-t3">Requests</p>
                          <p className="text-xs font-semibold text-t1">
                            {formatCompact(selectedNode.observed_calls)}
                          </p>
                        </div>
                        <div>
                          <p className="text-[8.5px] uppercase text-t3">Errors</p>
                          <p
                            className={cn(
                              "text-xs font-semibold",
                              !selectedNode.observed_calls ? "text-t3" : selectedNode.observed_errors > 0 ? "text-amber" : "text-green",
                            )}
                          >
                            {selectedNode.observed_calls
                              ? formatErrorRate(selectedNode.observed_errors, selectedNode.observed_calls)
                              : <span aria-label="No requests observed">—</span>}
                          </p>
                        </div>
                      </div>
                    )}

                    {/* Downstream Consumers */}
                    <div>
                      <div className="mb-1.5 flex items-center justify-between gap-2">
                        <p className="font-mono text-[10px] uppercase tracking-wider text-t3">
                          Called By (Downstream Consumers) ({consumers.length})
                        </p>
                        {consumers.length > 0 && (
                          <Link
                            to={`/services/${encodeURIComponent(selectedNode.id)}?tab=dependencies`}
                            className="font-mono text-[10px] text-accent hover:underline"
                          >
                            Blast radius &rarr;
                          </Link>
                        )}
                      </div>
                      {consumers.length > 0 ? (
                        <div className="space-y-1.5">
                          {consumers.slice(0, 6).map((consumer) => {
                            const namedOps = consumer.operations.filter((op) => op !== "*");
                            return (
                              <Link
                                key={consumer.serviceId}
                                to={`/services/${encodeURIComponent(consumer.serviceId)}`}
                                className="block rounded-md border border-line bg-bg px-2.5 py-2 transition-colors hover:border-line-strong"
                              >
                                <div className="flex flex-wrap items-center justify-between gap-1.5">
                                  <span className="truncate font-mono text-[11px] font-medium text-t1">
                                    {consumer.serviceName}
                                  </span>
                                  <div className="flex flex-wrap items-center gap-1">
                                    {consumer.crossRepo && (
                                      <span className="rounded border border-amber/35 bg-amber-dim px-1.5 py-px font-mono text-[9.5px] text-amber">
                                        cross-repo
                                      </span>
                                    )}
                                    <span className="rounded bg-bg-surface px-1.5 py-px font-mono text-[10px] text-accent">
                                      {consumer.operationCount > 0
                                        ? `${consumer.operationCount} ${consumer.operationCount === 1 ? "op" : "ops"}`
                                        : "wildcard"}
                                    </span>
                                  </div>
                                </div>
                                {(namedOps.length > 0 || consumer.callSites.length > 0) && (
                                  <div className="mt-1 space-y-0.5 font-mono text-[10px]">
                                    {namedOps.slice(0, 2).map((op) => (
                                      <p key={op} className="truncate text-t2">
                                        {op}
                                      </p>
                                    ))}
                                    {namedOps.length > 2 && (
                                      <p className="text-[9.5px] text-t3">+{namedOps.length - 2} more ops</p>
                                    )}
                                    {consumer.callSites[0] && (
                                      <p className="truncate text-[9.5px] text-t3">
                                        {consumer.callSites[0]}
                                        {consumer.callSites.length > 1 ? ` +${consumer.callSites.length - 1} more` : ""}
                                      </p>
                                    )}
                                  </div>
                                )}
                              </Link>
                            );
                          })}
                          {consumers.length > 6 && (
                            <Link
                              to={`/services/${encodeURIComponent(selectedNode.id)}?tab=dependencies`}
                              className="block font-mono text-[10.5px] text-accent hover:underline"
                            >
                              +{consumers.length - 6} more downstream callers &rarr;
                            </Link>
                          )}
                        </div>
                      ) : (
                        <p className="text-[11px] text-t3">No other mapped services call this node.</p>
                      )}
                    </div>

                    {/* Upstream Dependencies */}
                    <div>
                      <p className="mb-1.5 font-mono text-[10px] uppercase tracking-wider text-t3">
                        Calls Out (Upstream) ({dependencies.length})
                      </p>
                      {dependencies.length > 0 ? (
                        <div className="space-y-1">
                          {dependencies.slice(0, 6).map((dep) => (
                            <Link
                              key={dep.serviceId}
                              to={`/services/${encodeURIComponent(dep.serviceId)}`}
                              className="flex items-center justify-between gap-2 rounded-md border border-line bg-bg px-2.5 py-1.5 transition-colors hover:border-line-strong"
                            >
                              <span className="truncate font-mono text-[11px] text-t1">
                                {dep.serviceName}
                              </span>
                              <div className="flex shrink-0 items-center gap-1">
                                {dep.crossRepo && (
                                  <span className="rounded border border-amber/35 bg-amber-dim px-1.5 py-px font-mono text-[9.5px] text-amber">
                                    cross-repo
                                  </span>
                                )}
                                <span className="font-mono text-[10px] text-t3">
                                  {dep.operationCount > 0
                                    ? `${dep.operationCount} ${dep.operationCount === 1 ? "op" : "ops"}`
                                    : "link"}
                                </span>
                              </div>
                            </Link>
                          ))}
                          {dependencies.length > 6 && (
                            <Link
                              to={`/services/${encodeURIComponent(selectedNode.id)}?tab=dependencies`}
                              className="block font-mono text-[10.5px] text-accent hover:underline"
                            >
                              +{dependencies.length - 6} more upstream targets &rarr;
                            </Link>
                          )}
                        </div>
                      ) : (
                        <p className="text-[11px] text-t3">No outgoing calls mapped.</p>
                      )}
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
                        {exposesHeader}
                      </p>
                      {detailError ? (
                        <p role="alert" className="text-xs text-amber">Service details unavailable. {extractErrorMessage(detailError)}</p>
                      ) : detailPending ? (
                        <Skeleton className="h-8" />
                      ) : selectedDetail?.interfaces?.length ? (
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
                          {needs!.exposed_routes!.length > 4 && (
                            <p className="font-mono text-[10px] text-t3">
                              +{needs!.exposed_routes!.length - 4} more operations
                            </p>
                          )}
                        </div>
                      ) : hasInferredSurface ? (
                        <p className="text-[11px] text-t2">
                          {exposedSurface.label} discovered — open full detail to inspect.
                        </p>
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

                  <div className="space-y-2 border-t border-line p-3">
                    {hasApiMap && nodeKind === "service" && (
                      <Link to={"/?view=api&service=" + encodeURIComponent(selectedNode.name)}
                        className="block rounded-md border border-line-strong px-3 py-2 text-center text-xs font-medium text-accent">
                        View calls in API map →
                      </Link>
                    )}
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

        {/* In a local preview, use the space from empty panels for map navigation. */}
        <div className={cn("flex min-w-0 flex-col gap-4", largeMap && "xl:grid xl:grid-cols-3")}>
          {/* Static-first Impact Cards when no runtime OTLP traffic exists */}
          {!explore && !hasRuntimeTraffic && (
            <section className="rounded-xl border border-line bg-bg-raised p-4">
              <div className="mb-3 flex items-center justify-between gap-2">
                <h2 className="text-xs font-semibold uppercase tracking-wider text-t2">
                  Highest Blast-Radius Services
                </h2>
                <Link to="/services" className="font-mono text-[11px] text-accent hover:underline">
                  All services
                </Link>
              </div>
              {impactSummary.topImpactedServices.length === 0 ? (
                <p className="py-4 text-center text-xs text-t3">
                  No downstream caller links mapped yet.
                </p>
              ) : (
                <div className="space-y-2">
                  {impactSummary.topImpactedServices.slice(0, 6).map((item) => (
                    <Link
                      key={item.node.id}
                      to={`/services/${encodeURIComponent(item.node.id)}?tab=dependencies`}
                      className="block rounded-lg border border-line bg-bg p-2.5 transition-colors hover:border-line-strong"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex min-w-0 items-center gap-2">
                          <span
                            className="h-2 w-2 shrink-0 rounded-full"
                            style={{ backgroundColor: getNodeColor(item.node) }}
                          />
                          <span className="truncate font-mono text-xs font-medium text-t1">
                            {item.node.name}
                          </span>
                        </div>
                        <span className="shrink-0 rounded bg-accent-dim px-1.5 py-0.5 font-mono text-[10px] font-medium text-accent">
                          {item.consumerCount} {item.consumerCount === 1 ? "caller" : "callers"}
                        </span>
                      </div>
                      <div className="mt-1 flex flex-wrap items-center justify-between gap-2 font-mono text-[10.5px] text-t3">
                        <span>
                          {item.incomingOpCount > 0
                            ? `${item.incomingOpCount} incoming ${item.incomingOpCount === 1 ? "op link" : "op links"}`
                            : "wildcard link"}
                        </span>
                        <span>{item.exposedOpCount} exposed</span>
                      </div>
                    </Link>
                  ))}
                </div>
              )}
            </section>
          )}

          {!explore && !hasRuntimeTraffic && (
            <section className="rounded-xl border border-line bg-bg-raised p-4">
              <div className="mb-3 flex items-center justify-between gap-2">
                <h2 className="text-xs font-semibold uppercase tracking-wider text-t2">
                  Static Impact &amp; Coverage
                </h2>
                <Link to="/contracts" className="font-mono text-[11px] text-accent hover:underline">
                  Contracts
                </Link>
              </div>
              <dl className="space-y-2 text-xs">
                <div className="flex items-center justify-between gap-2 rounded-lg border border-line bg-bg px-3 py-2">
                  <dt className="text-t2">Operation links</dt>
                  <dd className="font-mono text-t1">
                    {impactSummary.exactOpLinks} exact
                    {impactSummary.wildcardLinks > 0 && (
                      <span className="text-t3"> · {impactSummary.wildcardLinks} wildcard</span>
                    )}
                  </dd>
                </div>
                <div className="flex items-center justify-between gap-2 rounded-lg border border-line bg-bg px-3 py-2">
                  <dt className="text-t2">Published contracts</dt>
                  <dd className="font-mono text-t1">
                    {impactSummary.publishedContractServices}{" "}
                    {impactSummary.publishedContractServices === 1 ? "service" : "services"}
                  </dd>
                </div>
                <div className="flex items-center justify-between gap-2 rounded-lg border border-line bg-bg px-3 py-2">
                  <dt className="text-t2">Code-inferred surfaces</dt>
                  <dd className="font-mono text-t1">
                    {impactSummary.inferredSurfaceServices}{" "}
                    {impactSummary.inferredSurfaceServices === 1 ? "service" : "services"}
                  </dd>
                </div>
                {(impactSummary.totalWorkflows > 0 || impactSummary.totalTopics > 0 || impactSummary.crossRepoEdges > 0) && (
                  <div className="flex flex-wrap gap-1.5 pt-0.5 font-mono text-[10.5px]">
                    {impactSummary.totalWorkflows > 0 && (
                      <span className="rounded border border-accent/25 bg-accent-dim px-2 py-0.5 text-accent">
                        {impactSummary.totalWorkflows} {impactSummary.totalWorkflows === 1 ? "workflow" : "workflows"}
                      </span>
                    )}
                    {impactSummary.totalTopics > 0 && (
                      <span className="rounded border border-amber/30 bg-amber-dim px-2 py-0.5 text-amber">
                        {impactSummary.totalTopics} {impactSummary.totalTopics === 1 ? "topic" : "topics"}
                      </span>
                    )}
                    {impactSummary.crossRepoEdges > 0 && (
                      <span className="rounded border border-line bg-bg px-2 py-0.5 text-t2">
                        {impactSummary.crossRepoEdges} cross-repo {impactSummary.crossRepoEdges === 1 ? "link" : "links"}
                      </span>
                    )}
                  </div>
                )}
              </dl>
              <p className="mt-3 border-t border-line pt-2.5 text-[11px] text-t3">
                Want live request rates or runtime drift?{" "}
                <Link to="/discovery#otlp" className="text-accent hover:underline">
                  Connect OTLP traces &rarr;
                </Link>
              </p>
            </section>
          )}

          {/* Pending ChangeSets */}
          <section hidden={Boolean(singleReview || (explore || !hasRuntimeTraffic) && !csError && csData && !pendingChangeSets.length)}
            className="rounded-xl border border-line bg-bg-raised p-4">
            <div className="mb-3 flex items-center justify-between">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-t2">
                Pending ChangeSets
              </h2>
              <Link to="/changesets?status=pending" className="font-mono text-[11px] text-accent hover:underline">
                View all
              </Link>
            </div>

            {csError ? (
              <p role="alert" className="text-xs text-amber">{extractErrorMessage(csError)}</p>
            ) : !csData ? (
              <Skeleton className="h-12" />
            ) : pendingChangeSets.length === 0 ? (
              <p className="py-4 text-center text-xs text-t3">
                No breaking ChangeSets awaiting approval.
              </p>
            ) : (
              <div className="space-y-2.5">
                {pendingChangeSets.slice(0, 4).map((cs) => {
                  const consumers = (cs.affected_services ?? []).map((service) => service.service_name);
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
                        <p className="line-clamp-2 text-xs font-medium text-t1">{cs.title}</p>
                        <StatusBadge status={cs.status} className="shrink-0" />
                      </div>
                      <div className="mt-1.5 flex items-center justify-between font-mono text-[10.5px] text-t3">
                        <span className="truncate text-accent">{cs.service_name}</span>
                        <span className="text-red">{breakingCount} breaking</span>
                      </div>
                      <div className="mt-2 flex items-center justify-between gap-2 text-[11px]">
                        <span className="truncate text-t2" title={consumers.join(", ")}>
                          {consumers.length ? `Affects ${consumers.join(", ")}` : "Caller coverage unknown"}
                        </span>
                        <span className="shrink-0 font-medium text-accent">Review &rarr;</span>
                      </div>
                    </Link>
                  );
                })}
              </div>
            )}
          </section>

          {/* Drift Highlights */}
          <section hidden={Boolean((explore || !hasRuntimeTraffic) && !driftError && driftData && !driftFindings.length)}
            className="rounded-xl border border-line bg-bg-raised p-4">
            <div className="mb-3 flex items-center justify-between">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-t2">
                Drift Highlights
              </h2>
              <Link to="/drift" className="font-mono text-[11px] text-accent hover:underline">
                View all ({driftFindings.length})
              </Link>
            </div>

            {driftError ? (
              <p role="alert" className="text-xs text-amber">{extractErrorMessage(driftError)}</p>
            ) : !driftData ? (
              <Skeleton className="h-12" />
            ) : driftFindings.length === 0 ? (
              <p className="py-4 text-center text-xs text-t3">
                {kpis.serverRequests ? "No drift detected in observed traffic." : "Send traces to compare traffic with contracts."}
              </p>
            ) : (
              <div className="space-y-2">
                {driftFindings.slice(0, 4).map((f, i) => (
                  <Link
                    key={`${f.kind}-${f.service_id}-${f.operation_key}-${i}`}
                    to={`/services/${f.service_id}?tab=drift`}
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
          <section hidden={Boolean((explore || !hasRuntimeTraffic) && !auditError && auditData && !activityItems.length)}
            className="rounded-xl border border-line bg-bg-raised p-4">
            <div className="mb-3 flex items-center justify-between">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-t2">
                Live Activity
              </h2>
              <Link to="/audit" className="font-mono text-[11px] text-accent hover:underline">
                Audit log
              </Link>
            </div>
            {auditError ? (
              <p role="alert" className="text-xs text-amber">{extractErrorMessage(auditError)}</p>
            ) : auditData ? (
              <ActivityFeed items={activityItems} />
            ) : <Skeleton className="h-12" />}
          </section>
          {navigation?.groups.map((group) => (
            <ExploreGroupCard key={group.title} group={group} />
          ))}
        </div>
      </div>
      {(explore || singleReview) && activeMetrics}
      </>}
    </div>
  );
}
