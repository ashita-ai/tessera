import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  api,
  loadServiceCatalog,
  type NodeKind,
  type ServiceInterface,
  type ServiceTier,
} from "@/lib/api";
import {
  LanguageBadge,
  MethodBadge,
  NodeKindBadge,
  ProtocolBadge,
  SeverityBadge,
  SourceBadge,
  StatusBadge,
  TierBadge,
} from "@/components/shared/Badges";
import { SLOBudgetBar } from "@/components/shared/SLOBudgetBar";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import { EmptyState, LoadError, Skeleton } from "@/components/shared/EmptyState";
import { BlastRadiusDiagram } from "@/components/graph/BlastRadiusDiagram";
import { invalidateDependencies } from "@/lib/queryInvalidation";
import { reviewsForService } from "@/lib/reviewSearch";
import { useChangeSets } from "@/lib/useChangeSets";
import { PublishContractModal } from "@/components/diff/PublishContractModal";
import { ContractSource } from "@/components/diff/ContractSource";
import {
  ChevronDownIcon,
  DatabaseIcon,
  EditIcon,
  ExternalLinkIcon,
  GlobeIcon,
  KeyEnvIcon,
  PlusIcon,
  QueueIcon,
  SearchIcon,
  TeamIcon,
  TrashIcon,
  UploadIcon,
} from "@/components/shared/Icons";
import {
  cn,
  driftKindLabel,
  extractErrorMessage,
  formatCompact,
  formatDate,
  formatLatency,
  formatTimestamp,
  getNodeColor,
  normalizeNodeKind,
} from "@/lib/utils";

export function ServiceDetailPage() {
  const { id } = useParams<{ id: string }>();
  return id ? <ServiceDetails key={id} id={id} /> : null;
}

function ServiceDetails({ id }: { id: string }) {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();

  const [params, setParams] = useSearchParams();
  const tab = params.get("tab");
  const activeTab = tab === "dependencies" || tab === "drift" ? tab : "interfaces";
  const tabsRef = useRef<HTMLDivElement>(null);
  const { changesets } = useChangeSets("pending");
  const [opSearch, setOpSearch] = useState("");
  const [collapsedIfaces, setCollapsedIfaces] = useState<Record<string, boolean>>({});
  const [historyIface, setHistoryIface] = useState<ServiceInterface | null>(null);
  const [selectedContractId, setSelectedContractId] = useState<string | null>(null);

  // Modals
  const [publishOpen, setPublishOpen] = useState(false);
  const [depOpen, setDepOpen] = useState(false);
  const [editOpen, setEditOpen] = useState(false);
  const [deleteConfirmOpen, setDeleteConfirmOpen] = useState(false);

  const { data: detail, isLoading, error } = useQuery({
    queryKey: ["service", id],
    queryFn: () => api.getService(id),
  });

  useEffect(() => {
    if (activeTab !== "interfaces" && detail?.service.id) {
      tabsRef.current?.scrollIntoView({ block: "start" });
    }
  }, [activeTab, detail?.service.id]);

  const { data: allServicesData } = useQuery({
    queryKey: ["services"],
    queryFn: loadServiceCatalog,
  });

  const { data: teamsData } = useQuery({
    queryKey: ["teams"],
    queryFn: api.listTeams,
  });

  const { data: blastData, error: blastError, refetch: refetchBlast } = useQuery({
    queryKey: ["blast-radius", detail?.service.id],
    queryFn: () => api.blastRadius(detail!.service.id),
    enabled: Boolean(detail?.service.id),
  });

  const { data: driftData, error: driftError, refetch: refetchDrift } = useQuery({
    queryKey: ["drift", detail?.service.id],
    queryFn: () => api.drift({ service_id: detail!.service.id }),
    enabled: Boolean(detail?.service.id),
  });

  const { data: historyContractsData, isLoading: historyLoading, error: historyError, refetch: refetchHistory } = useQuery({
    queryKey: ["contracts", historyIface?.id],
    queryFn: () => api.listContracts(historyIface!.id),
    enabled: Boolean(historyIface?.id),
  });

  const serviceNameById = useMemo(() => {
    const m = new Map<string, string>();
    for (const s of allServicesData?.services ?? []) {
      m.set(s.id, s.name);
    }
    return m;
  }, [allServicesData]);

  const observedByOp = useMemo(() => {
    const m = new Map<string, NonNullable<typeof detail>["observed_operations"][number]>();
    for (const o of detail?.observed_operations ?? []) {
      m.set(o.operation_key, o);
    }
    return m;
  }, [detail]);

  const deleteServiceMut = useMutation({
    mutationFn: () => api.deleteService(detail!.service.id),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["services"] });
      qc.invalidateQueries({ queryKey: ["topology"] });
      qc.invalidateQueries({ queryKey: ["stats"] });
      toast.success("Service deleted", `${detail!.service.name} was removed.`);
      navigate("/services");
    },
    onError: (err) => toast.error("Delete failed", extractErrorMessage(err)),
  });

  const deleteDepMut = useMutation({
    mutationFn: (depId: string) => api.deleteDependency(depId),
    onSuccess: () => {
      invalidateDependencies(qc);
      toast.success("Dependency removed");
    },
    onError: (err) => toast.error("Failed to remove dependency", extractErrorMessage(err)),
  });

  const promoteMut = useMutation({
    mutationFn: api.promoteEdge,
    onSuccess: () => {
      invalidateDependencies(qc);
      toast.success("Edge promoted to declared dependency");
    },
    onError: (err) => toast.error("Promote failed", extractErrorMessage(err)),
  });

  if (isLoading) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-24 w-full rounded-xl" />
        <Skeleton className="h-72 w-full rounded-xl" />
      </div>
    );
  }

  if (error || !detail) {
    return (
      <EmptyState
        title="Unable to load service"
        description={error ? extractErrorMessage(error) : "This service does not exist or was deleted."}
        action={
          <Link to="/services" className="rounded-md bg-accent px-3.5 py-1.5 text-xs font-semibold text-bg">
            Back to Services
          </Link>
        }
      />
    );
  }

  const { service, interfaces, upstream, downstream, observed_operations } = detail;
  const serviceDrift = driftData?.findings ?? [];
  const totalObservedCalls = (observed_operations ?? []).reduce((s, o) => s + (o.call_count || 0), 0);
  const historyContracts = historyContractsData?.contracts ?? [];
  const viewedContract =
    historyContracts.find((c) => c.id === selectedContractId) ?? historyContracts[0] ?? null;

  const reviews = reviewsForService(changesets, service.id);
  const nodeKind = normalizeNodeKind(service.kind);
  const rn = service.runtime_needs;
  const databases = rn?.databases ?? [];
  const queues = rn?.queues ?? [];
  const externalApis = rn?.external_apis ?? [];
  const envVars = rn?.env_vars ?? [];
  const inferredOwners = rn?.inferred_owners ?? [];
  const exposedRoutes = rn?.exposed_routes ?? [];
  const hasRuntimeNeeds =
    databases.length > 0 ||
    queues.length > 0 ||
    externalApis.length > 0 ||
    envVars.length > 0 ||
    inferredOwners.length > 0 ||
    exposedRoutes.length > 0;

  return (
    <div className="space-y-5 animate-enter [overflow-wrap:anywhere]">
      {/* Breadcrumb + Header */}
      <div className="rounded-xl border border-line bg-bg-raised p-5">
        <div className="flex flex-wrap items-center gap-2 font-mono text-[11px] text-t3">
          <Link to="/services" className="hover:text-accent">
            Services
          </Link>
          <span>/</span>
          <span className="text-t2">{service.name}</span>
        </div>

        <div className="mt-3 flex flex-wrap items-start justify-between gap-4">
          <div className="min-w-0 space-y-2">
            <div className="flex flex-wrap items-center gap-2.5">
              <span
                className="h-3 w-3 rounded-full"
                style={{ backgroundColor: getNodeColor(service) }}
              />
              <h1 className="font-mono text-xl font-semibold text-t1">{service.name}</h1>
              {service.display_name && service.display_name !== service.name && (
                <span className="text-sm text-t2">{service.display_name}</span>
              )}
              <NodeKindBadge kind={nodeKind} />
              {service.language && <LanguageBadge language={service.language} />}
              {nodeKind === "service" && <TierBadge tier={service.tier} />}
              <span className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] text-t3">
                {service.environment}
              </span>
            </div>

            {service.description && (
              <p className="max-w-3xl text-xs leading-relaxed text-t2">{service.description}</p>
            )}

            <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 pt-1 text-[11.5px] text-t3">
              <span>
                Team:{" "}
                <span className={service.owner_team_name ? "text-t2" : "text-t3"}>
                  {service.owner_team_name || "Optional (unassigned)"}
                </span>
              </span>
              {inferredOwners.length > 0 && (
                <span className="font-mono">
                  Maintainers:{" "}
                  <span className="text-accent">{inferredOwners.slice(0, 3).join(", ")}</span>
                </span>
              )}
              <span className="font-mono">
                OTel: <span className="text-accent">{service.otel_service_name}</span>
              </span>
              <span className="font-mono">
                Calls: <span className="text-t1">{formatCompact(totalObservedCalls)}</span>
              </span>
              {service.repo_url && (
                <a
                  href={service.repo_url}
                  target="_blank"
                  rel="noreferrer"
                  className="inline-flex items-center gap-1 font-mono text-t2 hover:text-accent"
                >
                  <span>Repository</span>
                  <ExternalLinkIcon className="h-3 w-3" />
                </a>
              )}
              {(service.tags ?? []).map((t) => (
                <span key={t} className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t2">
                  #{t}
                </span>
              ))}
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={() => setPublishOpen(true)}
              className="inline-flex items-center gap-1.5 rounded-md bg-accent px-3.5 py-2 text-xs font-semibold text-bg transition-opacity hover:opacity-90"
            >
              <UploadIcon className="h-3.5 w-3.5" />
              <span>Publish Contract</span>
            </button>
            <button
              type="button"
              onClick={() => setDepOpen(true)}
              className="inline-flex items-center gap-1.5 rounded-md border border-line-strong bg-bg px-3 py-2 text-xs font-medium text-t1 transition-colors hover:bg-bg-hover"
            >
              <PlusIcon className="h-3.5 w-3.5" />
              <span>Register Dependency</span>
            </button>
            <button
              type="button"
              onClick={() => setEditOpen(true)}
              className="rounded-md border border-line bg-bg p-2 text-t2 transition-colors hover:border-line-strong hover:text-t1"
              title="Edit service"
            >
              <EditIcon className="h-3.5 w-3.5" />
            </button>
            <button
              type="button"
              onClick={() => setDeleteConfirmOpen(true)}
              className="rounded-md border border-line bg-bg p-2 text-t3 transition-colors hover:border-red/40 hover:bg-red-dim hover:text-red"
              title="Delete service"
            >
              <TrashIcon className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      </div>

      {reviews.length > 0 && (
        <section className="rounded-xl border border-amber/30 bg-amber-dim px-4 py-3">
          <h2 className="text-xs font-semibold text-amber">Pending reviews for {service.name}</h2>
          <ul className="mt-1 divide-y divide-line">
            {reviews.slice(0, 3).map((review) => (
              <li key={review.id}>
                <Link
                  to={`/changesets/${review.id}`}
                  className="flex flex-wrap items-center justify-between gap-1 py-2 text-xs text-t1 hover:underline"
                >
                  <span>{review.title}</span>
                  <span className="text-accent">
                    {review.service_id === service.id ? "Review proposal" : `Review impact from ${review.service_name}`} &rarr;
                  </span>
                </Link>
              </li>
            ))}
          </ul>
          {reviews.length > 3 && (
            <Link to={`/changesets?status=pending&q=${encodeURIComponent(service.name)}`} className="text-xs text-accent hover:underline">
              Find all matching reviews &rarr;
            </Link>
          )}
        </section>
      )}

      {hasRuntimeNeeds ? (
        <section className="rounded-xl border border-line bg-bg-raised p-5">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line/70 pb-3">
            <div>
              <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
                What It Needs &amp; Ownership
              </h2>
              <p className="text-[11px] text-t3">
                Runtime dependencies, required environment variables, code-detected routes, and maintainers inferred from repos &amp; live infrastructure.
              </p>
            </div>
          </div>

          <div className="mt-4 grid gap-4 md:grid-cols-2 lg:grid-cols-3">
            {/* Databases & Caches */}
            <div className="rounded-lg border border-line bg-bg p-3.5">
              <div className="mb-2 flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-wider text-[#a5b4fc]">
                <DatabaseIcon className="h-3.5 w-3.5" />
                <span>Databases &amp; Caches ({databases.length})</span>
              </div>
              {databases.length > 0 ? (
                <div className="flex flex-wrap gap-1.5">
                  {databases.map((db) => (
                    <span
                      key={db}
                      className="rounded border border-[#818cf8]/35 bg-[#818cf8]/12 px-2 py-0.5 font-mono text-[11px] text-[#a5b4fc]"
                    >
                      {db}
                    </span>
                  ))}
                </div>
              ) : (
                <p className="text-[11px] text-t3">None detected yet</p>
              )}
            </div>

            {/* Queues & Topics */}
            <div className="rounded-lg border border-line bg-bg p-3.5">
              <div className="mb-2 flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-wider text-amber">
                <QueueIcon className="h-3.5 w-3.5" />
                <span>Queues &amp; Topics ({queues.length})</span>
              </div>
              {queues.length > 0 ? (
                <div className="flex flex-wrap gap-1.5">
                  {queues.map((q) => (
                    <span
                      key={q}
                      className="rounded border border-amber/35 bg-amber-dim px-2 py-0.5 font-mono text-[11px] text-amber"
                    >
                      {q}
                    </span>
                  ))}
                </div>
              ) : (
                <p className="text-[11px] text-t3">None detected yet</p>
              )}
            </div>

            {/* External APIs */}
            <div className="rounded-lg border border-line bg-bg p-3.5">
              <div className="mb-2 flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-wider text-[#f9a8d4]">
                <GlobeIcon className="h-3.5 w-3.5" />
                <span>External APIs ({externalApis.length})</span>
              </div>
              {externalApis.length > 0 ? (
                <div className="flex flex-wrap gap-1.5">
                  {externalApis.map((ext) => (
                    <span
                      key={ext}
                      className="rounded border border-[#f472b6]/35 bg-[#f472b6]/12 px-2 py-0.5 font-mono text-[11px] text-[#f9a8d4]"
                    >
                      {ext}
                    </span>
                  ))}
                </div>
              ) : (
                <p className="text-[11px] text-t3">None detected yet</p>
              )}
            </div>

            {/* Required Environment Variables */}
            <div className="rounded-lg border border-line bg-bg p-3.5 md:col-span-2 lg:col-span-2">
              <div className="mb-2 flex items-center justify-between gap-2">
                <span className="flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-wider text-t2">
                  <KeyEnvIcon className="h-3.5 w-3.5 text-accent" />
                  <span>Required Environment Variables ({envVars.length})</span>
                </span>
                {envVars.length > 0 && (
                  <span className="font-mono text-[9.5px] text-t3">onboarding cheat-sheet</span>
                )}
              </div>
              {envVars.length > 0 ? (
                <div className="flex flex-wrap gap-1.5">
                  {envVars.map((env) => (
                    <span
                      key={env}
                      className="rounded border border-line-strong bg-bg-surface px-2 py-0.5 font-mono text-[10.5px] text-t1"
                    >
                      {env}
                    </span>
                  ))}
                </div>
              ) : (
                <p className="text-[11px] text-t3">No required environment variables detected yet</p>
              )}
            </div>

            {/* Inferred Maintainers & Optional Team */}
            <div className="rounded-lg border border-line bg-bg p-3.5">
              <div className="mb-2 flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-wider text-accent">
                <TeamIcon className="h-3.5 w-3.5" />
                <span>Inferred Maintainers</span>
              </div>
              <div className="space-y-2">
                {service.owner_team_name && (
                  <div className="flex items-center gap-1.5 text-[11px]">
                    <span className="text-t3">Team:</span>
                    <span className="rounded border border-accent/25 bg-accent-dim px-2 py-0.5 font-mono text-[10.5px] text-accent">
                      {service.owner_team_name}
                    </span>
                  </div>
                )}
                {inferredOwners.length > 0 ? (
                  <div className="flex flex-wrap gap-1.5">
                    {inferredOwners.map((owner) => (
                      <span
                        key={owner}
                        className="rounded border border-line-strong bg-bg-surface px-2 py-0.5 font-mono text-[10.5px] text-t2"
                      >
                        {owner}
                      </span>
                    ))}
                  </div>
                ) : !service.owner_team_name ? (
                  <p className="text-[11px] text-t3">
                    No team assigned — scan a git repo to infer contributors automatically.
                  </p>
                ) : null}
              </div>
            </div>

            {/* Code-Detected Routes (shown when present) */}
            {exposedRoutes.length > 0 && (
              <div className="rounded-lg border border-line bg-bg p-3.5 md:col-span-2 lg:col-span-3">
                <div className="mb-2 flex items-center justify-between gap-2">
                  <span className="font-mono text-[10px] uppercase tracking-wider text-accent">
                    Code-Detected Routes ({exposedRoutes.length})
                  </span>
                  <span className="font-mono text-[9.5px] text-t3">
                    extracted directly from source handlers
                  </span>
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {exposedRoutes.map((route) => {
                    const parts = route.trim().split(/\s+/);
                    const hasMethod = parts.length >= 2 && /^[A-Z]+$/.test(parts[0]);
                    return (
                      <span
                        key={route}
                        className="inline-flex items-center gap-1.5 rounded border border-line bg-bg-raised px-2 py-1 font-mono text-[11px] text-t1"
                      >
                        {hasMethod ? (
                          <>
                            <MethodBadge method={parts[0]} className="min-w-0 px-1 py-0 text-[9px]" />
                            <span>{parts.slice(1).join(" ")}</span>
                          </>
                        ) : (
                          <span>{route}</span>
                        )}
                      </span>
                    );
                  })}
                </div>
              </div>
            )}
          </div>
        </section>
      ) : (
        <p className="text-xs text-t2">
          <Link to="/discovery#repo" className="text-accent hover:underline">Scan a repository</Link>{" "}
          to find runtime dependencies, routes and maintainers.
        </p>
      )}

      <div ref={tabsRef} role="group" aria-label="Service views" className="flex flex-wrap items-center gap-1 border-b border-line">

        {(
          [
            { id: "interfaces", label: "Interfaces & Operations", count: interfaces.length },
            {
              id: "dependencies",
              label: "Dependencies & Blast Radius",
              count: (upstream?.length ?? 0) + (downstream?.length ?? 0),
            },
            { id: "drift", label: "Drift", count: serviceDrift.length },
          ] as const
        ).map((t) => (
          <button
            key={t.id}
            type="button"
            aria-pressed={activeTab === t.id}
            onClick={() => setParams(t.id === "interfaces" ? {} : { tab: t.id }, { replace: true })}
            className={cn(
              "relative flex items-center gap-2 px-4 py-2.5 text-xs font-medium transition-colors",
              activeTab === t.id ? "text-accent" : "text-t3 hover:text-t2",
            )}
          >
            <span>{t.label}</span>
            <span
              className={cn(
                "rounded-full px-1.5 py-px font-mono text-[10px]",
                t.id === "drift" && t.count > 0
                  ? "bg-amber-dim text-amber"
                  : "bg-bg-surface text-t3",
              )}
            >
              {t.count}
            </span>
            {activeTab === t.id && (
              <span className="absolute bottom-0 left-0 right-0 h-0.5 bg-accent" />
            )}
          </button>
        ))}
      </div>

      {/* TAB 1: Interfaces & Operations */}
      {activeTab === "interfaces" && (
        <div className="space-y-4">
          {interfaces.length > 0 && (
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div className="relative w-full max-w-sm">
                <SearchIcon className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-t3" />
                <input
                  type="text"
                  value={opSearch}
                  onChange={(e) => setOpSearch(e.target.value)}
                  aria-label="Search operations, fields, or status codes"
                  placeholder="Search operations, fields, or status codes..."
                  className="w-full rounded-md border border-line bg-bg-raised py-1.5 pl-8 pr-3 text-xs text-t1 placeholder:text-t3 focus:border-line-strong"
                />
              </div>
              <span className="font-mono text-[11px] text-t3">
                {interfaces.reduce((sum, i) => sum + (i.active_contract?.operations?.length ?? 0), 0)}{" "}
                contracted operations
              </span>
            </div>
          )}

          {interfaces.length === 0 ? (
            <EmptyState
              title="No interfaces published yet"
              description="Publish an OpenAPI, gRPC (.proto), or GraphQL SDL contract to enable operation catalogs, breaking-change detection, and SLO drift checks."
              action={
                <button
                  type="button"
                  onClick={() => setPublishOpen(true)}
                  className="rounded-md bg-accent px-3.5 py-1.5 text-xs font-semibold text-bg"
                >
                  Publish First Contract
                </button>
              }
            />
          ) : (
            interfaces.map((iface) => {
              const contract = iface.active_contract;
              const guarantees = contract?.guarantees;
              const collapsed = collapsedIfaces[iface.id] ?? false;
              const q = opSearch.trim().toLowerCase();
              const ops = (contract?.operations ?? []).filter((op) => {
                if (!q) return true;
                return (
                  op.key.toLowerCase().includes(q) ||
                  op.path.toLowerCase().includes(q) ||
                  (op.summary || "").toLowerCase().includes(q) ||
                  (op.request_fields ?? []).some((f) => f.toLowerCase().includes(q)) ||
                  (op.response_fields ?? []).some((f) => f.toLowerCase().includes(q))
                );
              });

              return (
                <div
                  key={iface.id}
                  className="overflow-hidden rounded-xl border border-line bg-bg-raised"
                >
                  <div className="flex flex-wrap items-center justify-between gap-3 border-b border-line px-4 py-3.5">
                    <button
                      type="button"
                      onClick={() =>
                        setCollapsedIfaces((prev) => ({ ...prev, [iface.id]: !collapsed }))
                      }
                      className="flex min-w-0 items-center gap-2.5 text-left"
                    >
                      <ChevronDownIcon
                        className={cn(
                          "h-4 w-4 text-t3 transition-transform",
                          collapsed && "-rotate-90",
                        )}
                      />
                      <ProtocolBadge protocol={iface.protocol} />
                      <span className="font-mono text-sm font-semibold text-t1">{iface.name}</span>
                      {contract && (
                        <span className="rounded border border-accent/25 bg-accent-dim px-2 py-0.5 font-mono text-[10.5px] text-accent">
                          v{contract.version}
                        </span>
                      )}
                      <span className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] uppercase text-t3">
                        compat: {iface.compatibility_mode}
                      </span>
                    </button>

                    <div className="flex flex-wrap items-center gap-2">
                      {/* SLO Guarantee Badges */}
                      {guarantees?.latency_p99_ms && (
                        <span className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] text-t2">
                          p99 &le; {guarantees.latency_p99_ms}ms
                        </span>
                      )}
                      {guarantees?.availability_pct && (
                        <span className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] text-t2">
                          SLA {guarantees.availability_pct}%
                        </span>
                      )}
                      {guarantees?.rate_limit_rps && (
                        <span className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] text-t2">
                          {guarantees.rate_limit_rps} rps
                        </span>
                      )}
                      {guarantees?.auth_scheme && (
                        <span className="rounded border border-line bg-bg px-2 py-0.5 font-mono text-[10px] text-t2">
                          auth: {guarantees.auth_scheme}
                        </span>
                      )}
                      {guarantees?.idempotent && (
                        <span className="rounded border border-accent/25 bg-accent-dim px-2 py-0.5 font-mono text-[10px] text-accent">
                          idempotent
                        </span>
                      )}

                      <button
                        type="button"
                        onClick={() => {
                          setHistoryIface(iface);
                          setSelectedContractId(contract?.id ?? null);
                        }}
                        className="rounded-md border border-line-strong bg-bg px-2.5 py-1 font-mono text-[10.5px] text-t2 transition-colors hover:border-accent/40 hover:text-accent"
                      >
                        Version History &amp; Spec
                      </button>
                    </div>
                  </div>

                  {!collapsed && (
                    <div className="overflow-x-auto">
                      {ops.length === 0 ? (
                        <p className="px-4 py-6 text-center text-xs text-t3">
                          {opSearch ? "No operations match your filter." : "No operations extracted."}
                        </p>
                      ) : (
                        <table className="w-full text-left">
                          <thead>
                            <tr className="border-b border-line bg-bg/50 font-mono text-[10px] uppercase tracking-wider text-t3">
                              <th className="px-4 py-2.5 font-medium">Operation</th>
                              <th className="px-4 py-2.5 font-medium">Request Fields</th>
                              <th className="px-4 py-2.5 font-medium">Response Fields</th>
                              <th className="px-4 py-2.5 font-medium">Status</th>
                              <th className="px-4 py-2.5 font-medium text-right">Live OTLP</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-line/60 text-xs">
                            {ops.map((op) => {
                              const obs = observedByOp.get(op.key);
                              return (
                                <tr key={op.key} className="hover:bg-bg-hover/40">
                                  <td className="px-4 py-3 align-top">
                                    <div className="flex items-center gap-2">
                                      <MethodBadge method={op.method} />
                                      <span className="font-mono text-xs font-medium text-t1">
                                        {op.path || op.key}
                                      </span>
                                      {op.deprecated && (
                                        <span className="rounded bg-amber-dim px-1.5 py-px font-mono text-[9.5px] text-amber">
                                          deprecated
                                        </span>
                                      )}
                                    </div>
                                    {op.summary && (
                                      <p className="mt-1 text-[11px] text-t3">{op.summary}</p>
                                    )}
                                  </td>
                                  <td className="px-4 py-3 align-top">
                                    <div className="flex max-w-[220px] flex-wrap gap-1">
                                      {(op.request_fields ?? []).slice(0, 6).map((f) => (
                                        <span
                                          key={f}
                                          className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t2"
                                        >
                                          {f}
                                        </span>
                                      ))}
                                      {(op.request_fields?.length ?? 0) === 0 && (
                                        <span className="text-[11px] text-t3">—</span>
                                      )}
                                    </div>
                                  </td>
                                  <td className="px-4 py-3 align-top">
                                    <div className="flex max-w-[240px] flex-wrap gap-1">
                                      {(op.response_fields ?? []).slice(0, 6).map((f) => (
                                        <span
                                          key={f}
                                          className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-accent/90"
                                        >
                                          {f}
                                        </span>
                                      ))}
                                      {(op.response_fields?.length ?? 0) === 0 && (
                                        <span className="text-[11px] text-t3">—</span>
                                      )}
                                    </div>
                                  </td>
                                  <td className="px-4 py-3 align-top">
                                    <div className="flex flex-wrap gap-1 font-mono text-[10px] text-t3">
                                      {(op.status_codes ?? []).length > 0
                                        ? op.status_codes!.map((sc) => (
                                            <span key={sc} className="rounded border border-line bg-bg px-1.5 py-0.5">
                                              {sc}
                                            </span>
                                          ))
                                        : "—"}
                                    </div>
                                  </td>
                                  <td className="px-4 py-3 align-top text-right">
                                    {obs ? (
                                      <div className="inline-flex flex-col items-end gap-1">
                                        <span className="font-mono text-[11px] text-t1">
                                          {formatCompact(obs.call_count)} calls &middot;{" "}
                                          <span className="text-t2">{formatLatency(obs.latency_p99_ms)}</span>
                                        </span>
                                        {guarantees?.latency_p99_ms && obs.latency_p99_ms > 0 && (
                                          <SLOBudgetBar
                                            observedMs={obs.latency_p99_ms}
                                            budgetMs={guarantees.latency_p99_ms}
                                            compact
                                            className="w-36"
                                          />
                                        )}
                                      </div>
                                    ) : (
                                      <span className="font-mono text-[10.5px] text-t3">no traffic</span>
                                    )}
                                  </td>
                                </tr>
                              );
                            })}
                          </tbody>
                        </table>
                      )}
                    </div>
                  )}
                </div>
              );
            })
          )}
        </div>
      )}

      {/* TAB 2: Dependencies & Blast Radius */}
      {activeTab === "dependencies" && (
        <div className="space-y-6">
          <div className="grid gap-5 lg:grid-cols-2">
            {/* Upstream Dependencies (What this service calls) */}
            <div className="rounded-xl border border-line bg-bg-raised p-4">
              <div className="mb-3 flex items-center justify-between">
                <div>
                  <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
                    Upstream Dependencies
                  </h2>
                  <p className="text-[11px] text-t3">Services that {service.name} calls</p>
                </div>
                <button
                  type="button"
                  onClick={() => setDepOpen(true)}
                  className="rounded border border-line-strong bg-bg px-2 py-1 font-mono text-[10.5px] text-t2 hover:text-accent"
                >
                  + Add
                </button>
              </div>

              {(upstream?.length ?? 0) === 0 ? (
                <p className="py-6 text-center text-xs text-t3">No upstream dependencies recorded.</p>
              ) : (
                <div className="divide-y divide-line/60">
                  {upstream.map((dep) => {
                    const targetName =
                      dep.producer_service_name ||
                      serviceNameById.get(dep.producer_service_id) ||
                      dep.producer_service_id.slice(0, 8);
                    return (
                      <div key={dep.id} className="flex items-start justify-between gap-3 py-3 first:pt-0 last:pb-0">
                        <div className="min-w-0 space-y-1">
                          <div className="flex flex-wrap items-center gap-2">
                            <Link
                              to={`/services/${dep.producer_service_id}`}
                              className="font-mono text-xs font-semibold text-t1 hover:text-accent"
                            >
                              {targetName}
                            </Link>
                            <SourceBadge source={dep.source} />
                            <span className="font-mono text-[11px] text-accent">
                              {dep.operation_key}
                            </span>
                          </div>
                          {(dep.used_fields?.length ?? 0) > 0 && (
                            <div className="flex flex-wrap gap-1">
                              {dep.used_fields!.map((f) => (
                                <span
                                  key={f}
                                  className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t2"
                                >
                                  {f}
                                </span>
                              ))}
                            </div>
                          )}
                          <p className="font-mono text-[10.5px] text-t3">
                            {formatCompact(dep.call_count)} calls &middot; p99 {formatLatency(dep.latency_p99_ms)}
                          </p>
                        </div>
                        <div className="flex shrink-0 items-center gap-1.5">
                          {dep.source === "otlp" && (
                            <button
                              type="button"
                              onClick={() =>
                                promoteMut.mutate({
                                  consumer_service_id: dep.consumer_service_id,
                                  producer_service_id: dep.producer_service_id,
                                  operation_key: dep.operation_key,
                                })
                              }
                              className="rounded border border-accent/30 bg-accent-dim px-2 py-1 font-mono text-[10px] text-accent hover:bg-accent-mid"
                            >
                              Promote
                            </button>
                          )}
                          <button
                            type="button"
                            onClick={() => deleteDepMut.mutate(dep.id)}
                            className="rounded p-1 text-t3 hover:bg-red-dim hover:text-red"
                            title="Delete dependency"
                          >
                            <TrashIcon className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>

            {/* Downstream Consumers (Who calls this service) */}
            <div className="rounded-xl border border-line bg-bg-raised p-4">
              <div className="mb-3">
                <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
                  Downstream Consumers
                </h2>
                <p className="text-[11px] text-t3">Services that depend on {service.name}</p>
              </div>

              {(downstream?.length ?? 0) === 0 ? (
                <p className="py-6 text-center text-xs text-t3">
                  No downstream consumers recorded.{" "}
                  <Link to="/discovery#otlp" className="text-accent hover:underline">Connect traces</Link>{" "}
                  or register a dependency from the calling service.
                </p>
              ) : (
                <div className="divide-y divide-line/60">
                  {downstream.map((dep) => {
                    const consumerName =
                      dep.consumer_service_name ||
                      serviceNameById.get(dep.consumer_service_id) ||
                      dep.consumer_service_id.slice(0, 8);
                    return (
                      <div key={dep.id} className="flex items-start justify-between gap-3 py-3 first:pt-0 last:pb-0">
                        <div className="min-w-0 space-y-1">
                          <div className="flex flex-wrap items-center gap-2">
                            <Link
                              to={`/services/${dep.consumer_service_id}`}
                              className="font-mono text-xs font-semibold text-t1 hover:text-accent"
                            >
                              {consumerName}
                            </Link>
                            <SourceBadge source={dep.source} />
                            <span className="font-mono text-[11px] text-accent">
                              {dep.operation_key}
                            </span>
                          </div>
                          {(dep.used_fields?.length ?? 0) > 0 && (
                            <div className="flex flex-wrap gap-1">
                              {dep.used_fields!.map((f) => (
                                <span
                                  key={f}
                                  className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t2"
                                >
                                  {f}
                                </span>
                              ))}
                            </div>
                          )}
                          <p className="font-mono text-[10.5px] text-t3">
                            {formatCompact(dep.call_count)} calls &middot; p99 {formatLatency(dep.latency_p99_ms)}
                          </p>
                        </div>
                        <div className="flex shrink-0 items-center gap-1.5">
                          {dep.source === "otlp" && (
                            <button
                              type="button"
                              onClick={() =>
                                promoteMut.mutate({
                                  consumer_service_id: dep.consumer_service_id,
                                  producer_service_id: dep.producer_service_id,
                                  operation_key: dep.operation_key,
                                })
                              }
                              className="rounded border border-accent/30 bg-accent-dim px-2 py-1 font-mono text-[10px] text-accent hover:bg-accent-mid"
                            >
                              Promote
                            </button>
                          )}
                          <button
                            type="button"
                            onClick={() => deleteDepMut.mutate(dep.id)}
                            className="rounded p-1 text-t3 hover:bg-red-dim hover:text-red"
                            title="Delete dependency"
                          >
                            <TrashIcon className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          </div>

          {/* Visual Transitive Blast Radius Diagram */}
          <div className="rounded-xl border border-line bg-bg-raised p-4">
            <div className="mb-3.5">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
                Transitive Blast Radius
              </h2>
              <p className="text-[11px] text-t3">
                Multi-hop downstream propagation if a breaking change ships to {service.name}.
              </p>
            </div>
            {blastError ? (
              <LoadError resource="blast radius" error={blastError} retry={refetchBlast} />
            ) : blastData ? (
              <BlastRadiusDiagram blast={blastData} />
            ) : (
              <Skeleton className="h-48 w-full rounded-lg" />
            )}
          </div>
        </div>
      )}

      {/* TAB 3: Per-Service Drift */}
      {activeTab === "drift" && (
        <div className="space-y-3">
          {driftError ? (
            <LoadError resource="drift findings" error={driftError} retry={refetchDrift} />
          ) : !driftData ? (
            <Skeleton className="h-24 w-full rounded-lg" />
          ) : serviceDrift.length === 0 ? (
            <EmptyState
              title="No drift detected for this service"
              description="No discrepancies found in the available data."
              action={!totalObservedCalls && <Link className="text-xs text-accent" to="/discovery#otlp">Connect traces to check live traffic &rarr;</Link>}
            />
          ) : (
            serviceDrift.map((f, i) => (
              <div
                key={`${f.kind}-${f.operation_key}-${i}`}
                className="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-line bg-bg-raised p-4"
              >
                <div className="min-w-0 flex-1 space-y-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <SeverityBadge severity={f.severity} />
                    <span className="font-mono text-[11px] uppercase tracking-wider text-amber">
                      {driftKindLabel(f.kind)}
                    </span>
                    {f.operation_key && (
                      <span className="font-mono text-xs font-medium text-t1">{f.operation_key}</span>
                    )}
                    {f.consumer_name && (
                      <span className="font-mono text-[11px] text-accent">
                        caller: {f.consumer_name}
                      </span>
                    )}
                  </div>
                  <p className="text-xs text-t2">{f.message}</p>
                </div>

                <div className="flex shrink-0 items-center gap-3">
                  {f.observed_p99_ms && f.expected_p99_ms ? (
                    <SLOBudgetBar
                      observedMs={f.observed_p99_ms}
                      budgetMs={f.expected_p99_ms}
                      className="w-48"
                    />
                  ) : null}

                  {f.kind === "undeclared_consumer" && f.consumer_service_id && (
                    <button
                      type="button"
                      onClick={() =>
                        promoteMut.mutate({
                          consumer_service_id: f.consumer_service_id!,
                          producer_service_id: f.service_id,
                          operation_key: f.operation_key,
                        })
                      }
                      className="rounded-md border border-accent/35 bg-accent-dim px-3 py-1.5 font-mono text-[11px] font-medium text-accent transition-colors hover:bg-accent-mid"
                    >
                      Promote to Declared
                    </button>
                  )}
                </div>
              </div>
            ))
          )}
        </div>
      )}

      {/* Version History & Raw Spec Modal */}
      <Modal
        open={Boolean(historyIface)}
        onClose={() => setHistoryIface(null)}
        title={`Version History — ${historyIface?.name ?? ""}`}
        subtitle="Immutable contract revisions and raw protocol specifications."
        size="xl"
      >
        {historyLoading ? (
          <Skeleton className="h-64 w-full rounded-lg" />
        ) : historyError ? (
          <LoadError resource="contract history" error={historyError} retry={refetchHistory} />
        ) : historyContracts.length === 0 ? (
          <p className="py-8 text-center text-xs text-t3">No published versions found.</p>
        ) : (
          <div className="grid gap-4 md:grid-cols-[220px_minmax(0,1fr)]">
            <div className="space-y-1.5">
              {historyContracts.map((c) => {
                const active = viewedContract?.id === c.id;
                return (
                  <button
                    key={c.id}
                    type="button"
                    aria-pressed={active}
                    onClick={() => setSelectedContractId(c.id)}
                    className={cn(
                      "w-full rounded-lg border px-3 py-2.5 text-left transition-colors",
                      active
                        ? "border-accent/40 bg-accent-dim"
                        : "border-line bg-bg hover:border-line-strong",
                    )}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono text-xs font-semibold text-t1">v{c.version}</span>
                      <StatusBadge status={c.status} />
                    </div>
                    <p className="mt-1 font-mono text-[10px] text-t3">
                      {formatDate(c.published_at)} &middot; {c.operations?.length ?? 0} ops
                    </p>
                  </button>
                );
              })}
            </div>

            {viewedContract && (
              <div className="min-w-0 space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-bg px-3.5 py-2.5 font-mono text-[11px]">
                  <div className="flex items-center gap-2">
                    <ProtocolBadge protocol={viewedContract.protocol} />
                    <span className="text-t1">v{viewedContract.version}</span>
                    {viewedContract.commit_sha && (
                      <span className="text-t3">{viewedContract.commit_sha.slice(0, 8)}</span>
                    )}
                  </div>
                  <span className="text-t3">{formatTimestamp(viewedContract.published_at)}</span>
                </div>
                <ContractSource key={viewedContract.id} protocol={viewedContract.protocol} spec={viewedContract.raw_spec} />
              </div>
            )}
          </div>
        )}
      </Modal>

      {publishOpen && (
        <PublishContractModal
          key={service.id}
          onClose={() => setPublishOpen(false)}
          serviceId={service.id}
          serviceName={service.name}
          existingInterfaces={interfaces}
        />
      )}

      {/* Register Dependency Modal */}
      <RegisterDependencyModal
        open={depOpen}
        onClose={() => setDepOpen(false)}
        consumerServiceId={service.id}
        consumerServiceName={service.name}
        allServices={(allServicesData?.services ?? []).filter((s) => s.id !== service.id)}
      />

      {/* Edit Service Modal */}
      <EditServiceModal
        open={editOpen}
        onClose={() => setEditOpen(false)}
        service={service}
        teams={teamsData?.teams ?? []}
      />

      {/* Delete Confirm Modal */}
      <Modal
        open={deleteConfirmOpen}
        onClose={() => setDeleteConfirmOpen(false)}
        title={`Delete ${service.name}?`}
        subtitle="This soft-deletes the service from the active topology."
        size="sm"
      >
        <p className="text-xs text-t2">
          Are you sure you want to delete <span className="font-mono text-t1">{service.name}</span>?
          Audit logs remain preserved.
        </p>
        <div className="mt-4 flex justify-end gap-2">
          <button
            type="button"
            onClick={() => setDeleteConfirmOpen(false)}
            className="rounded-md border border-line px-3 py-1.5 text-xs text-t2 hover:bg-bg-hover"
          >
            Cancel
          </button>
          <button
            type="button"
            disabled={deleteServiceMut.isPending}
            onClick={() => deleteServiceMut.mutate()}
            className="rounded-md bg-red px-3.5 py-1.5 text-xs font-semibold text-bg hover:opacity-90 disabled:opacity-50"
          >
            {deleteServiceMut.isPending ? "Deleting..." : "Delete Service"}
          </button>
        </div>
      </Modal>
    </div>
  );
}

/* ── Register Dependency Modal ─────────────────────────────────────── */
function RegisterDependencyModal({
  open,
  onClose,
  consumerServiceId,
  consumerServiceName,
  allServices,
}: {
  open: boolean;
  onClose: () => void;
  consumerServiceId: string;
  consumerServiceName: string;
  allServices: Array<{ id: string; name: string }>;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [producerId, setProducerId] = useState("");
  const [operationKey, setOperationKey] = useState("*");
  const [usedFieldsRaw, setUsedFieldsRaw] = useState("");

  const effectiveProducer = producerId || allServices[0]?.id || "";

  const mut = useMutation({
    mutationFn: api.upsertDependency,
    onSuccess: () => {
      invalidateDependencies(qc);
      toast.success("Dependency registered");
      setOperationKey("*");
      setUsedFieldsRaw("");
      onClose();
    },
    onError: (err) => toast.error("Failed to register dependency", extractErrorMessage(err)),
  });

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (!effectiveProducer) return;
    const usedFields = usedFieldsRaw
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    mut.mutate({
      consumer_service_id: consumerServiceId,
      producer_service_id: effectiveProducer,
      operation_key: operationKey.trim() || "*",
      used_fields: usedFields.length ? usedFields : undefined,
      source: "declared",
    });
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title="Register Dependency"
      subtitle={`Declare an upstream dependency called by ${consumerServiceName}.`}
      size="sm"
    >
      <form onSubmit={handleSubmit} className="space-y-3.5">
        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Producer Service *
          </label>
          <select
            value={effectiveProducer}
            onChange={(e) => setProducerId(e.target.value)}
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            required
          >
            {allServices.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </div>

        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Operation Key
          </label>
          <input
            type="text"
            value={operationKey}
            onChange={(e) => setOperationKey(e.target.value)}
            placeholder="GET /orders/{id} or *"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
          />
        </div>

        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Used Fields (comma-separated, optional)
          </label>
          <input
            type="text"
            value={usedFieldsRaw}
            onChange={(e) => setUsedFieldsRaw(e.target.value)}
            placeholder="id, status, total_cents"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
          />
          <p className="mt-1 text-[11px] text-t3">
            Enables field-aware impact filtering so unrelated breaking changes do not block this consumer.
          </p>
        </div>

        <div className="flex justify-end gap-2 border-t border-line pt-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-line px-3 py-1.5 text-xs text-t2 hover:bg-bg-hover"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={!effectiveProducer || mut.isPending}
            className="rounded-md bg-accent px-4 py-1.5 text-xs font-semibold text-bg disabled:opacity-50"
          >
            {mut.isPending ? "Saving..." : "Save Dependency"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

/* ── Edit Service Modal ────────────────────────────────────────────── */
function EditServiceModal({
  open,
  onClose,
  service,
  teams,
}: {
  open: boolean;
  onClose: () => void;
  service: {
    id: string;
    name: string;
    display_name?: string;
    description?: string;
    owner_team_id?: string;
    kind?: NodeKind;
    language?: string;
    repo_url?: string;
    otel_service_name: string;
    tier: ServiceTier;
    tags?: string[];
  };
  teams: Array<{ id: string; name: string }>;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [displayName, setDisplayName] = useState(service.display_name || "");
  const [description, setDescription] = useState(service.description || "");
  const [kind, setKind] = useState<NodeKind>(normalizeNodeKind(service.kind));
  const [language, setLanguage] = useState(service.language || "");
  const [ownerTeamId, setOwnerTeamId] = useState(service.owner_team_id || "");
  const [tier, setTier] = useState<ServiceTier>(service.tier);
  const [repoUrl, setRepoUrl] = useState(service.repo_url || "");
  const [otelName, setOtelName] = useState(service.otel_service_name);
  const [tagsRaw, setTagsRaw] = useState((service.tags ?? []).join(", "));

  useEffect(() => {
    if (open) {
      setDisplayName(service.display_name || "");
      setDescription(service.description || "");
      setKind(normalizeNodeKind(service.kind));
      setLanguage(service.language || "");
      setOwnerTeamId(service.owner_team_id || "");
      setTier(service.tier);
      setRepoUrl(service.repo_url || "");
      setOtelName(service.otel_service_name);
      setTagsRaw((service.tags ?? []).join(", "));
    }
  }, [open, service]);

  const mut = useMutation({
    mutationFn: (body: Parameters<typeof api.updateService>[1]) =>
      api.updateService(service.id, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["service", service.id] });
      qc.invalidateQueries({ queryKey: ["services"] });
      qc.invalidateQueries({ queryKey: ["topology"] });
      toast.success("Service updated");
      onClose();
    },
    onError: (err) => toast.error("Update failed", extractErrorMessage(err)),
  });

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    mut.mutate({
      display_name: displayName.trim(),
      description: description.trim(),
      kind,
      language: language.trim() || undefined,
      owner_team_id: ownerTeamId || "",
      tier,
      repo_url: repoUrl.trim(),
      otel_service_name: otelName.trim() || service.name,
      tags: tagsRaw
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean),
    });
  };

  return (
    <Modal open={open} onClose={onClose} title={`Edit ${service.name}`} size="md">
      <form onSubmit={handleSubmit} className="space-y-3">
        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Node Kind
            </label>
            <select
              value={kind}
              onChange={(e) => setKind(e.target.value as NodeKind)}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            >
              <option value="service">service</option>
              <option value="database">database</option>
              <option value="queue">queue</option>
              <option value="external">external</option>
            </select>
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Language / Tech
            </label>
            <input
              type="text"
              value={language}
              onChange={(e) => setLanguage(e.target.value)}
              placeholder="go, typescript, postgres, kafka"
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            />
          </div>
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Display Name
            </label>
            <input
              type="text"
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 text-xs text-t1"
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Owner Team (Optional)
            </label>
            <select
              value={ownerTeamId}
              onChange={(e) => setOwnerTeamId(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 text-xs text-t1"
            >
              <option value="">No team (unassigned)</option>
              {teams.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </select>
          </div>
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Tier
            </label>
            <select
              value={tier}
              onChange={(e) => setTier(e.target.value as ServiceTier)}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            >
              <option value="critical">critical</option>
              <option value="standard">standard</option>
              <option value="internal">internal</option>
            </select>
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              OTel service.name
            </label>
            <input
              type="text"
              value={otelName}
              onChange={(e) => setOtelName(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            />
          </div>
        </div>
        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Repo URL
          </label>
          <input
            type="text"
            value={repoUrl}
            onChange={(e) => setRepoUrl(e.target.value)}
            className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
          />
        </div>
        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Description
          </label>
          <textarea
            rows={2}
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            className="w-full rounded-md border border-line bg-bg px-3 py-1.5 text-xs text-t1"
          />
        </div>
        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Tags (comma-separated)
          </label>
          <input
            type="text"
            value={tagsRaw}
            onChange={(e) => setTagsRaw(e.target.value)}
            className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
          />
        </div>
        <div className="flex justify-end gap-2 border-t border-line pt-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-line px-3 py-1.5 text-xs text-t2 hover:bg-bg-hover"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={mut.isPending}
            className="rounded-md bg-accent px-4 py-1.5 text-xs font-semibold text-bg disabled:opacity-50"
          >
            {mut.isPending ? "Saving..." : "Save Changes"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
