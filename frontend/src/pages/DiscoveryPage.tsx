import { useEffect, useState, type FormEvent } from "react";
import { Link, useLocation } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  api,
  type DiscoverScanResult,
  type InfraDiscoveryResponse,
  type Protocol,
  type NodeKind,
  type SyncReport,
} from "@/lib/api";
import { LanguageBadge, NodeKindBadge, StatusBadge } from "@/components/shared/Badges";
import { EmptyState, LoadError, Skeleton } from "@/components/shared/EmptyState";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import {
  ArrowRightIcon,
  CheckIcon,
  CopyIcon,
  DockerIcon,
  FolderScanIcon,
  GitBranchIcon,
  KubernetesIcon,
  PlusIcon,
  PulseIcon,
  RefreshIcon,
  TrashIcon,
} from "@/components/shared/Icons";
import { KubernetesResults } from "@/components/discovery/KubernetesResults";
import { helmPreview, kubernetesScope, localKubernetesImport } from "@/lib/kubernetes";
import { ScanResults } from "@/components/discovery/ScanResults";
import { hasScanResults, skipsPublication } from "@/lib/scanReport";
import { traceSettings } from "@/lib/traceSetup";
import { invalidateContracts } from "@/lib/queryInvalidation";
import { cn, extractErrorMessage, formatDate } from "@/lib/utils";

const LOCAL_IMPORT = localKubernetesImport(window.location.origin);
const SDK_SETUP = traceSettings(window.location.origin);

const OTEL_COLLECTOR_SNIPPET = `receivers:
  otlp:
    protocols:
      grpc: {}
      http: {}
processors:
  batch: {}
exporters:
  otlphttp/tessera:
    endpoint: ${window.location.origin}
service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlphttp/tessera]`;

interface TracePreset {
  id: NodeKind;
  label: string;
  consumer: string;
  producer: string;
  operation: string;
  protocol: Protocol;
  latency: string;
}

const TRACE_PRESETS: TracePreset[] = [
  {
    id: "service",
    label: "Service → Service",
    consumer: "checkout-bff",
    producer: "payments-service",
    operation: "payments.v1.PaymentsService/AuthorizePayment",
    protocol: "grpc",
    latency: "42",
  },
  {
    id: "database",
    label: "Service → Database",
    consumer: "orders-service",
    producer: "postgres-orders",
    operation: "SELECT orders",
    protocol: "openapi",
    latency: "8",
  },
  {
    id: "queue",
    label: "Service → Queue",
    consumer: "orders-service",
    producer: "kafka-events",
    operation: "PUBLISH order.created",
    protocol: "asyncapi",
    latency: "12",
  },
  {
    id: "external",
    label: "Service → External",
    consumer: "payments-service",
    producer: "stripe-api",
    operation: "POST /v1/charges",
    protocol: "openapi",
    latency: "145",
  },
];

export function DiscoveryPage() {
  const qc = useQueryClient();
  const toast = useToast();
  const location = useLocation();

  useEffect(() => {
    if (!location.hash) return;
    const el = document.getElementById(location.hash.slice(1));
    if (el) {
      el.scrollIntoView({ behavior: "smooth", block: "start" });
    }
  }, [location.hash]);

  // Repositories
  const [repoModalOpen, setRepoModalOpen] = useState(false);
  const [syncBanner, setSyncBanner] = useState<{ repoName: string; report: SyncReport } | null>(null);
  const [syncingId, setSyncingId] = useState<string | null>(null);

  // Repo / folder scanner
  const [scanPath, setScanPath] = useState(".");
  const [scanTeamId, setScanTeamId] = useState("");
  const [synthesizeContracts, setSynthesizeContracts] = useState(true);

  // Docker discovery
  const [dockerResult, setDockerResult] = useState<InfraDiscoveryResponse | null>(null);
  const [dockerError, setDockerError] = useState<string | null>(null);

  // Kubernetes discovery
  const [k8sNamespace, setK8sNamespace] = useState("");
  const [k8sContext, setK8sContext] = useState("");
  const scope = kubernetesScope(k8sContext, k8sNamespace);

  // OTLP traffic simulator
  const [activePreset, setActivePreset] = useState<NodeKind>("service");
  const [simConsumer, setSimConsumer] = useState(TRACE_PRESETS[0].consumer);
  const [simProducer, setSimProducer] = useState(TRACE_PRESETS[0].producer);
  const [simOp, setSimOp] = useState(TRACE_PRESETS[0].operation);
  const [simLatency, setSimLatency] = useState(TRACE_PRESETS[0].latency);
  const [simProtocol, setSimProtocol] = useState<Protocol>(TRACE_PRESETS[0].protocol);
  const [showCollectorYaml, setShowCollectorYaml] = useState(false);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);

  const { data: teamsData } = useQuery({
    queryKey: ["teams"],
    queryFn: api.listTeams,
  });
  const teams = teamsData?.teams ?? [];

  const { data: reposData, isLoading: reposLoading, error: reposError, refetch: refetchRepos } = useQuery({
    queryKey: ["repos"],
    queryFn: api.listRepos,
    retry: false,
  });
  const repos = reposData?.repos ?? [];

  const invalidateGraph = () => {
    qc.invalidateQueries({ queryKey: ["services"] });
    invalidateContracts(qc);
  };

  const syncMut = useMutation({
    mutationFn: (vars: { id: string; name: string }) => {
      setSyncingId(vars.id);
      return api.syncRepo(vars.id);
    },
    onSuccess: (report, vars) => {
      setSyncingId(null);
      setSyncBanner({ repoName: vars.name, report });
      qc.invalidateQueries({ queryKey: ["repos"] });
      invalidateGraph();
      if (report.errors?.length) {
        toast.error("Repository sync incomplete", report.errors[0]);
        return;
      }
      toast.success(
        `Synced ${vars.name}`,
        `${report.services_discovered?.length ?? 0} service(s), ${report.contracts_published} contract(s) published, ${report.dependencies_inferred} dep(s) inferred.`,
      );
    },
    onError: (err) => {
      setSyncingId(null);
      setSyncBanner(null);
      qc.invalidateQueries({ queryKey: ["repos"] });
      invalidateGraph();
      toast.error("Repository sync failed", extractErrorMessage(err));
    },
  });

  const deleteRepoMut = useMutation({
    mutationFn: api.deleteRepo,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["repos"] });
      qc.invalidateQueries({ queryKey: ["stats"] });
      toast.success("Repository removed");
    },
    onError: (err) => toast.error("Delete failed", extractErrorMessage(err)),
  });

  const scanMut = useMutation({
    mutationFn: (autoImport: boolean) =>
      api.discoverScan({
        path: scanPath.trim(),
        owner_team_id: scanTeamId || undefined,
        auto_import: autoImport,
        synthesize_contracts: synthesizeContracts,
      }),
    onSuccess: (res, autoImport) => {
      if (!hasScanResults(res) && !res.report?.errors?.length) {
        toast.info("No services or contracts found", "Check the scan path or try a repository with an API definition.");
        return;
      }
      if (autoImport) invalidateGraph();
      if (res.implementation_findings?.some(skipsPublication)) {
        toast.error("Invalid OpenAPI specification", "See Source checks for files that need a fix before publication.");
        return;
      }
      if (autoImport) {
        if (res.report?.errors?.length) {
          toast.error("Import incomplete", res.report.errors[0]);
          return;
        }
        toast.success(
          "Repo scanned & mapped",
          `Nodes mapped · ${res.report?.services_discovered?.length ?? 0}   Contracts published · ${res.report?.contracts_published ?? 0}`,
        );
      } else {
        toast.info(
          "Repo scan preview ready",
          "Review contracts, client copies and connections before importing.",
        );
      }
    },
    onError: (_err, autoImport) => {
      if (autoImport) invalidateGraph();
    },
  });

  const scanResult = scanMut.data;

  const dockerMut = useMutation({
    mutationFn: (autoImport: boolean) => {
      setDockerResult(null);
      setDockerError(null);
      return api.discoverDocker(autoImport);
    },
    onSuccess: (res, autoImport) => {
      setDockerResult(res);
      if (autoImport) {
        invalidateGraph();
        toast.success(
          "Docker containers imported",
          `Mapped ${res.nodes?.length ?? 0} node(s) and ${res.edges?.length ?? 0} link(s).`,
        );
      } else {
        toast.info(
          "Docker scan complete",
          `Found ${res.nodes?.length ?? 0} running container(s) and ${res.edges?.length ?? 0} env-linked edge(s).`,
        );
      }
    },
    onError: (err) => {
      const msg = extractErrorMessage(err);
      setDockerError(msg);
      toast.error("Docker scan failed", msg);
    },
  });

  const k8sMut = useMutation({
    mutationFn: (autoImport: boolean) => api.discoverK8s({ ...scope, auto_import: autoImport }),
    onSettled: (_result, _error, autoImport) => {
      if (autoImport) invalidateGraph();
    },
    onSuccess: (res) => {
      if (res.report?.errors?.length) {
        toast.error("Import incomplete", res.report.errors[0]);
      } else if (res.imported && res.nodes?.length) {
        toast.success("Kubernetes map updated");
      }
    },
  });
  const k8sResult = k8sMut.data;

  const simMut = useMutation({
    mutationFn: () =>
      api.simulateTrace({
        consumer_service: simConsumer.trim(),
        producer_service: simProducer.trim(),
        kind: activePreset,
        operation: simOp.trim(),
        latency_ms: Number(simLatency) || 35,
        protocol: simProtocol,
      }),
    onSuccess: (res) => {
      invalidateGraph();
      toast.success(
        "Test OTLP trace ingested",
        `${res.spans_processed} spans · ${res.services_discovered} nodes · ${res.edges_recorded} edge(s) recorded.`,
      );
    },
    onError: (err) => toast.error("Trace simulation failed", extractErrorMessage(err)),
  });

  const applyPreset = (p: TracePreset) => {
    setActivePreset(p.id);
    setSimConsumer(p.consumer);
    setSimProducer(p.producer);
    setSimOp(p.operation);
    setSimProtocol(p.protocol);
    setSimLatency(p.latency);
  };

  const copyText = async (key: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      toast.error("Clipboard unavailable", "Select the settings and copy them manually.");
      return;
    }
    setCopiedKey(key);
    window.setTimeout(() => setCopiedKey(null), 1800);
  };

  return (
    <div className="space-y-6 animate-enter">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold text-t1">Plug In &amp; Discover</h1>
          <p className="text-xs text-t3">
            Start with Kubernetes or Docker to map workloads, scan code for contracts, or connect traces to see actual calls. Teams are optional.
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Link
            to="/"
            className="inline-flex items-center gap-1.5 rounded-md border border-line-strong bg-bg-raised px-3 py-2 text-xs font-medium text-t1 transition-colors hover:border-accent/40 hover:text-accent"
          >
            <span>Open Topology Map</span>
            <ArrowRightIcon className="h-3.5 w-3.5" />
          </Link>
          <button
            type="button"
            onClick={() => setRepoModalOpen(true)}
            className="inline-flex items-center gap-1.5 rounded-md bg-accent px-3.5 py-2 text-xs font-semibold text-bg transition-opacity hover:opacity-90"
          >
            <PlusIcon className="h-3.5 w-3.5" />
            <span>Connect Git Repo</span>
          </button>
        </div>
      </div>

      {/* Live Sync Result Banner */}
      {syncBanner && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-accent/35 bg-accent-dim px-4 py-3 text-xs">
          <div className="space-y-0.5">
            <p className="font-semibold text-accent">
              {syncBanner.report.errors?.length ? "Sync incomplete" : "Sync complete"} · {syncBanner.repoName}
              {syncBanner.report.commit_sha && (
                <span className="ml-2 font-mono text-[10.5px] text-t2">
                  @{syncBanner.report.commit_sha.slice(0, 8)}
                </span>
              )}
            </p>
            <p className="text-t2">
              {syncBanner.report.services_discovered?.length ?? 0} services discovered &middot;{" "}
              {syncBanner.report.specs_found} specs &middot;{" "}
              {syncBanner.report.contracts_published} contracts published &middot;{" "}
              {syncBanner.report.changesets_created} ChangeSets opened &middot;{" "}
              {syncBanner.report.dependencies_inferred} dependencies inferred
            </p>
            <ImportErrors report={syncBanner.report} />
          </div>
          <button
            type="button"
            onClick={() => setSyncBanner(null)}
            className="font-mono text-[11px] text-t2 hover:text-t1"
          >
            Dismiss
          </button>
        </div>
      )}

      {/* 4 INSTANT PLUG-IN CARDS (2x2 Grid) */}
      <div className="grid gap-5 lg:grid-cols-2">
        <section id="k8s" aria-labelledby="k8s-title" className="flex min-w-0 flex-col rounded-xl border border-line bg-bg-raised">
          <div className="flex items-center gap-2.5 border-b border-line px-5 py-3.5">
            <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-amber/30 bg-amber-dim text-amber">
              <KubernetesIcon className="h-3.5 w-3.5" />
            </span>
            <div>
              <h2 id="k8s-title" className="text-xs font-semibold uppercase tracking-wider text-t1">Kubernetes</h2>
              <p className="text-[11px] text-t3">Map workloads, Service aliases and inferred connections.</p>
            </div>
          </div>

          <div className="flex-1 space-y-4 p-5 text-xs leading-relaxed text-t2">
            <p id="k8s-scope">
              Tessera uses <code className="text-t1">kubectl</code> on the server. Leave both fields blank
              to use the server’s current context and query all namespaces.
            </p>
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="block font-medium">
                Server context
                <input
                  type="text"
                  aria-describedby="k8s-scope"
                  value={k8sContext}
                  disabled={k8sMut.isPending}
                  onChange={(event) => { k8sMut.reset(); setK8sContext(event.target.value); }}
                  placeholder="Current context"
                  className="mt-1 block w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-t1 placeholder:text-t3"
                />
              </label>
              <label className="block font-medium">
                Namespace
                <input
                  type="text"
                  aria-describedby="k8s-scope"
                  value={k8sNamespace}
                  disabled={k8sMut.isPending}
                  onChange={(event) => { k8sMut.reset(); setK8sNamespace(event.target.value); }}
                  placeholder="All namespaces"
                  className="mt-1 block w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-t1 placeholder:text-t3"
                />
              </label>
            </div>
            <p>Preview reads the selected scope. Import scans it and saves the resulting map in Tessera.</p>
            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                disabled={k8sMut.isPending}
                onClick={() => k8sMut.mutate(false)}
                className="rounded-md border border-line-strong bg-bg px-3.5 py-1.5 font-medium text-t1 hover:bg-bg-hover disabled:opacity-50"
              >
                {k8sMut.isPending && !k8sMut.variables ? "Previewing…" : "Preview cluster"}
              </button>
              <button
                type="button"
                disabled={k8sMut.isPending}
                onClick={() => k8sMut.mutate(true)}
                className="rounded-md bg-accent px-3.5 py-1.5 font-semibold text-bg hover:opacity-90 disabled:opacity-50"
              >
                {k8sMut.isPending && k8sMut.variables ? "Importing…" : "Import cluster"}
              </button>
              {k8sResult?.imported && !!k8sResult.nodes?.length && (
                <Link to="/" className="ml-auto inline-flex items-center gap-1 text-accent hover:underline">
                  View on map <ArrowRightIcon className="h-3 w-3" />
                </Link>
              )}
            </div>

            {k8sMut.error && (
              <div role="alert" className="rounded-lg border border-amber/30 bg-amber-dim p-3 text-amber [overflow-wrap:anywhere]">
                <p className="font-semibold">{k8sMut.variables ? "Kubernetes import failed" : "Kubernetes preview failed"}</p>
                <p className="mt-1 text-t1">{extractErrorMessage(k8sMut.error)}</p>
                <p className="mt-1 text-t2">Check the server’s context and read permissions, or use kubectl on your machine below.</p>
              </div>
            )}

            {k8sResult && (
              <>
                <ImportErrors report={k8sResult.report} />
                <KubernetesResults result={k8sResult} />
              </>
            )}

            {LOCAL_IMPORT && (
              <details className="space-y-2 border-t border-line pt-3">
                <summary className="cursor-pointer font-medium text-accent">Use kubectl on your machine</summary>
                <p>
                  Replace <code>dev</code> and <code>shop</code> with your context and namespace.
                  This replaces that namespace’s map on this server. Your kubeconfig and environment
                  values stay local. Authenticated servers require an admin key.
                </p>
                <code className="block rounded-md border border-line bg-bg p-2 text-[11px] text-t1 [overflow-wrap:anywhere]">{LOCAL_IMPORT}</code>
                <button type="button" className="font-medium text-accent hover:underline"
                  onClick={() => copyText("local-import", LOCAL_IMPORT)}>
                  {copiedKey === "local-import" ? "Copied" : "Copy example command"}
                </button>
              </details>
            )}

            <div className="space-y-1.5 border-t border-line pt-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h3 className="font-medium text-t1">Preview a Helm chart offline</h3>
                <button type="button" aria-label="Copy Helm preview command"
                  onClick={() => copyText("helm", helmPreview)}
                  className="inline-flex items-center gap-1 text-accent hover:underline">
                  {copiedKey === "helm" ? <CheckIcon className="h-3 w-3" /> : <CopyIcon className="h-3 w-3" />}
                  <span role="status">{copiedKey === "helm" ? "Copied" : "Copy"}</span>
                </button>
              </div>
              <p>Run in a terminal with your local chart path. This reads rendered manifests without contacting a cluster.</p>
              <code className="block rounded-md border border-line bg-bg p-2 text-[11px] text-t1 [overflow-wrap:anywhere]">{helmPreview}</code>
            </div>
          </div>
        </section>

        {/* Scan a repository or folder */}
        <section id="repo" className="flex min-w-0 flex-col rounded-xl border border-line bg-bg-raised">
          <div className="flex items-center justify-between gap-2 border-b border-line px-5 py-3.5">
            <div className="flex items-center gap-2.5">
              <span className="flex h-7 w-7 items-center justify-center rounded-md border border-accent/25 bg-accent-dim text-accent">
                <FolderScanIcon className="h-3.5 w-3.5" />
              </span>
              <div>
                <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
                  Scan Any Repo / Folder
                </h2>
                <p className="text-[11px] text-t3">
                  Zero-config code, routes, DBs, queues, env vars &amp; git maintainers
                </p>
              </div>
            </div>
            <span className="rounded border border-accent/25 bg-accent-dim px-2 py-0.5 font-mono text-[10px] text-accent">
              Server
            </span>
          </div>

          <div className="flex-1 space-y-4 p-5">
            <div className="grid gap-3 sm:grid-cols-[minmax(0,1fr)_185px]">
              <div>
                <label className="mb-1 block text-[10.5px] font-medium uppercase tracking-wider text-t3">
                  Path on the Tessera server or Git URL
                </label>
                <input
                  type="text"
                  aria-label="Path on the Tessera server or Git URL"
                  value={scanPath}
                  disabled={scanMut.isPending}
                  onChange={(e) => { scanMut.reset(); setScanPath(e.target.value); }}
                  placeholder=". or /Users/you/code/my-repo"
                  className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1 placeholder:text-t3 focus:border-accent"
                />
              </div>
              <div>
                <label className="mb-1 block text-[10.5px] font-medium uppercase tracking-wider text-t3">
                  Team (Optional)
                </label>
                <select
                  aria-label="Team for discovered services"
                  value={scanTeamId}
                  disabled={scanMut.isPending}
                  onChange={(e) => { scanMut.reset(); setScanTeamId(e.target.value); }}
                  className="w-full rounded-md border border-line bg-bg px-2.5 py-2 text-xs text-t1 focus:border-accent"
                >
                  <option value="">No team / infer from git</option>
                  {teams.map((t) => (
                    <option key={t.id} value={t.id}>
                      {t.name}
                    </option>
                  ))}
                </select>
              </div>
            </div>

            <label className="flex cursor-pointer items-center gap-2.5 rounded-lg border border-line bg-bg px-3 py-2 text-xs text-t2">
              <input
                type="checkbox"
                checked={synthesizeContracts}
                disabled={scanMut.isPending}
                onChange={(e) => { scanMut.reset(); setSynthesizeContracts(e.target.checked); }}
                className="accent-[#5eead4]"
              />
              <span>Generate OpenAPI contracts from Go, TypeScript or Python routes</span>
            </label>

            <p className="text-xs leading-relaxed text-t2">
              Preview reads the project without changing your map. Scan &amp; Map imports services and
              dependencies, publishes eligible contracts and opens reviews for changes that need approval.
            </p>

            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                disabled={!scanPath.trim() || scanMut.isPending}
                onClick={() => scanMut.mutate(false)}
                className="rounded-md border border-line-strong bg-bg px-3.5 py-1.5 text-xs font-medium text-t1 transition-colors hover:bg-bg-hover disabled:opacity-50"
              >
                {scanMut.isPending && !scanMut.variables ? "Scanning…" : "Preview"}
              </button>
              <button
                type="button"
                disabled={!scanPath.trim() || scanMut.isPending}
                onClick={() => scanMut.mutate(true)}
                className="rounded-md bg-accent px-3.5 py-1.5 text-xs font-semibold text-bg transition-opacity hover:opacity-90 disabled:opacity-50"
              >
                {scanMut.isPending && scanMut.variables ? "Mapping…" : "Scan & Map"}
              </button>
              {scanResult?.imported && !!scanResult.report?.services_discovered?.length && (
                <Link
                  to="/"
                  className="ml-auto inline-flex items-center gap-1 font-mono text-[11px] text-accent hover:underline"
                >
                  View on map <ArrowRightIcon className="h-3 w-3" />
                </Link>
              )}
            </div>

            {scanMut.error && (
              <p role="alert" className="break-words rounded-md border border-red/30 bg-red-dim p-3 text-xs text-red">
                {extractErrorMessage(scanMut.error)}
              </p>
            )}

            {scanResult && (
              <section aria-label="Repository scan results" className="min-w-0 space-y-3 rounded-lg border border-line bg-bg p-3 [overflow-wrap:anywhere]">
                <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line pb-2">
                  <h3 className="text-xs font-semibold text-t1">{scanResult.imported ? "Import results" : "Scan preview"}</h3>
                  <span className="font-mono text-[11px] text-t2">{scanResult.path}</span>
                </div>
                <ImportErrors
                  report={scanResult.report}
                  collapsed={scanResult.implementation_findings?.some(skipsPublication) || (scanResult.report?.errors?.length ?? 0) > 3}
                />
                <ScanGuidance result={scanResult} />
                {hasScanResults(scanResult) && <ScanResults result={scanResult} />}
              </section>
            )}
          </div>
        </section>

        {/* Live Docker containers */}
        <section id="docker" className="flex min-w-0 flex-col rounded-xl border border-line bg-bg-raised">
          <div className="flex items-center justify-between gap-2 border-b border-line px-5 py-3.5">
            <div className="flex items-center gap-2.5">
              <span className="flex h-7 w-7 items-center justify-center rounded-md border border-[#818cf8]/30 bg-[#818cf8]/10 text-[#818cf8]">
                <DockerIcon className="h-3.5 w-3.5" />
              </span>
              <div>
                <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
                  Live Docker Containers
                </h2>
                <p className="text-[11px] text-t3">
                  Inspect running containers, databases, caches &amp; env-linked connections
                </p>
              </div>
            </div>
            <span className="rounded border border-[#818cf8]/30 bg-[#818cf8]/10 px-2 py-0.5 font-mono text-[10px] text-[#a5b4fc]">
              docker ps
            </span>
          </div>

          <div className="flex-1 space-y-4 p-5">
            <p className="text-xs leading-relaxed text-t3">
              Reads the Tessera server's Docker daemon to auto-classify running services, Postgres/Redis/Mongo databases, Kafka/RabbitMQ brokers, and cross-container links inferred from environment URLs and networks.
            </p>

            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                disabled={dockerMut.isPending}
                onClick={() => dockerMut.mutate(false)}
                className="rounded-md border border-line-strong bg-bg px-3.5 py-1.5 text-xs font-medium text-t1 transition-colors hover:bg-bg-hover disabled:opacity-50"
              >
                {dockerMut.isPending ? "Inspecting..." : "Scan Running Docker"}
              </button>
              <button
                type="button"
                disabled={dockerMut.isPending}
                onClick={() => dockerMut.mutate(true)}
                className="rounded-md bg-accent px-3.5 py-1.5 text-xs font-semibold text-bg transition-opacity hover:opacity-90 disabled:opacity-50"
              >
                Import Running Docker
              </button>
              {dockerResult?.imported && (
                <Link
                  to="/"
                  className="ml-auto inline-flex items-center gap-1 font-mono text-[11px] text-accent hover:underline"
                >
                  View on map <ArrowRightIcon className="h-3 w-3" />
                </Link>
              )}
            </div>

            {dockerError && (
              <div className="rounded-lg border border-amber/30 bg-amber-dim px-3.5 py-2.5 text-xs text-amber">
                <p className="font-semibold">Docker daemon unavailable</p>
                <p className="mt-0.5 text-[11px] text-t2">{dockerError}</p>
              </div>
            )}

            {dockerResult && <InfraResultPanel result={dockerResult} emptyMessage="No running Docker containers detected on this host." />}
          </div>
        </section>

        {/* Live OTLP traffic */}
        <section id="otlp" className="flex min-w-0 flex-col rounded-xl border border-line bg-bg-raised">
          <div className="flex items-center justify-between gap-2 border-b border-line px-5 py-3.5">
            <div className="flex items-center gap-2.5">
              <span className="flex h-7 w-7 items-center justify-center rounded-md border border-[#f472b6]/30 bg-[#f472b6]/10 text-[#f472b6]">
                <PulseIcon className="h-3.5 w-3.5" />
              </span>
              <div>
                <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
                  Live OTLP Traffic
                </h2>
                <p className="text-[11px] text-t3">
                  Stream real traces from any OpenTelemetry SDK or simulate calls
                </p>
              </div>
            </div>
            <span className="rounded border border-accent/25 bg-accent-dim px-2 py-0.5 font-mono text-[10px] text-accent">
              POST /v1/traces
            </span>
          </div>

          <div className="flex-1 space-y-3.5 p-5">
            {/* Trace SDK settings */}
            <div>
              <div className="mb-1 flex items-center justify-between">
                <span className="font-mono text-[10px] uppercase tracking-wider text-t3">
                  OTLP/HTTP trace settings
                </span>
                <div className="flex items-center gap-3">
                  <button
                    type="button"
                    onClick={() => setShowCollectorYaml((v) => !v)}
                    className="font-mono text-[10px] text-t3 hover:text-accent"
                  >
                    {showCollectorYaml ? "Hide Collector YAML" : "Collector YAML"}
                  </button>
                  <button
                    type="button"
                    onClick={() =>
                      copyText("env", SDK_SETUP)
                    }
                    className="inline-flex items-center gap-1 font-mono text-[10px] text-t3 hover:text-accent"
                  >
                    {copiedKey === "env" ? (
                      <CheckIcon className="h-3 w-3 text-green" />
                    ) : (
                      <CopyIcon className="h-3 w-3" />
                    )}
                    <span>{copiedKey === "env" ? "Copied" : "Copy"}</span>
                  </button>
                </div>
              </div>
              <pre className="overflow-x-auto rounded-lg border border-line bg-bg px-3 py-2 font-mono text-[11px] text-accent">
                {SDK_SETUP}
              </pre>
            </div>

            {showCollectorYaml && (
              <div>
                <div className="mb-1 flex items-center justify-between">
                  <span className="font-mono text-[10px] uppercase tracking-wider text-t3">
                    OpenTelemetry Collector Config
                  </span>
                  <button
                    type="button"
                    onClick={() => copyText("yaml", OTEL_COLLECTOR_SNIPPET)}
                    className="inline-flex items-center gap-1 font-mono text-[10px] text-t3 hover:text-accent"
                  >
                    {copiedKey === "yaml" ? (
                      <CheckIcon className="h-3 w-3 text-green" />
                    ) : (
                      <CopyIcon className="h-3 w-3" />
                    )}
                    <span>{copiedKey === "yaml" ? "Copied" : "Copy"}</span>
                  </button>
                </div>
                <pre className="overflow-x-auto rounded-lg border border-line bg-bg p-3 font-mono text-[10.5px] leading-relaxed text-t2">
                  {OTEL_COLLECTOR_SNIPPET}
                </pre>
              </div>
            )}

            {/* Interactive Simulate Trace with Service/DB/Queue/External Presets */}
            <form
              onSubmit={(e) => {
                e.preventDefault();
                simMut.mutate();
              }}
              className="space-y-3 rounded-lg border border-line bg-bg p-3.5"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-mono text-[10.5px] font-semibold uppercase tracking-wider text-t1">
                  Simulate Trace
                </span>
                <div className="flex flex-wrap items-center gap-1">
                  {TRACE_PRESETS.map((p) => (
                    <button
                      key={p.id}
                      type="button"
                      onClick={() => applyPreset(p)}
                      className={cn(
                        "rounded px-1.5 py-0.5 font-mono text-[9.5px] transition-colors",
                        activePreset === p.id
                          ? "bg-accent-dim text-accent"
                          : "bg-bg-raised text-t3 hover:text-t2",
                      )}
                    >
                      {p.label}
                    </button>
                  ))}
                </div>
              </div>

              <div className="grid gap-2.5 sm:grid-cols-2">
                <div>
                  <label className="mb-1 block text-[10px] uppercase tracking-wider text-t3">
                    Caller Service
                  </label>
                  <input
                    type="text"
                    value={simConsumer}
                    onChange={(e) => setSimConsumer(e.target.value)}
                    placeholder="checkout-bff"
                    className="w-full rounded border border-line bg-bg-raised px-2.5 py-1.5 font-mono text-xs text-t1"
                    required
                  />
                </div>
                <div>
                  <label className="mb-1 block text-[10px] uppercase tracking-wider text-t3">
                    Target (Service / DB / Queue)
                  </label>
                  <input
                    type="text"
                    value={simProducer}
                    onChange={(e) => setSimProducer(e.target.value)}
                    placeholder="postgres-orders"
                    className="w-full rounded border border-line bg-bg-raised px-2.5 py-1.5 font-mono text-xs text-t1"
                    required
                  />
                </div>
              </div>

              <div className="grid gap-2.5 sm:grid-cols-[minmax(0,1fr)_96px_84px]">
                <div>
                  <label className="mb-1 block text-[10px] uppercase tracking-wider text-t3">
                    Operation
                  </label>
                  <input
                    type="text"
                    value={simOp}
                    onChange={(e) => setSimOp(e.target.value)}
                    placeholder="GET /orders/{id}"
                    className="w-full rounded border border-line bg-bg-raised px-2.5 py-1.5 font-mono text-xs text-t1"
                    required
                  />
                </div>
                <div>
                  <label className="mb-1 block text-[10px] uppercase tracking-wider text-t3">
                    {activePreset === "service" ? "Protocol" : "Target"}
                  </label>
                  <select
                    disabled={activePreset !== "service"}
                    value={simProtocol}
                    onChange={(e) => setSimProtocol(e.target.value as Protocol)}
                    className="w-full rounded border border-line bg-bg-raised px-2 py-1.5 font-mono text-xs text-t1"
                  >
                    {activePreset === "service" ? (
                      <>
                        <option value="openapi">HTTP</option>
                        <option value="grpc">gRPC</option>
                        <option value="graphql">GraphQL</option>
                      </>
                    ) : <option value={simProtocol}>{activePreset}</option>}
                  </select>
                </div>
                <div>
                  <label className="mb-1 block text-[10px] uppercase tracking-wider text-t3">
                    Latency
                  </label>
                  <input
                    type="number"
                    min={1}
                    value={simLatency}
                    onChange={(e) => setSimLatency(e.target.value)}
                    className="w-full rounded border border-line bg-bg-raised px-2 py-1.5 font-mono text-xs text-t1"
                  />
                </div>
              </div>

              <p className="text-[11px] text-t3">Test traffic is saved to this map and can affect reviews.</p>
              <button
                type="submit"
                disabled={simMut.isPending}
                className="w-full rounded-md bg-accent py-2 text-xs font-semibold text-bg transition-opacity hover:opacity-90 disabled:opacity-50"
              >
                {simMut.isPending ? "Ingesting OTLP Span..." : "Send Test OTLP Trace"}
              </button>
              {simMut.data && (
                <p role="status" className="text-xs text-t2">
                  Recorded {simMut.data.spans_processed} spans.{" "}
                  <Link to="/" className="text-accent hover:underline">See the updated map &rarr;</Link>
                </p>
              )}
            </form>
          </div>
        </section>
      </div>

      {/* CONTINUOUS GIT REPOSITORIES SECTION */}
      <section className="rounded-xl border border-line bg-bg-raised">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-line px-5 py-3.5">
          <div className="flex items-center gap-2">
            <GitBranchIcon className="h-4 w-4 text-accent" />
            <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
              Connected Git Repositories ({repos.length})
            </h2>
          </div>
          <span className="font-mono text-[11px] text-t3">
            Continuously syncs routes, specs, Compose/K8s links, env vars &amp; git maintainers
          </span>
        </div>

        <div className="p-4">
          {reposLoading ? (
            <Skeleton className="h-28 w-full rounded-lg" />
          ) : reposError ? (
            <LoadError resource="repositories" error={reposError} retry={refetchRepos} />
          ) : repos.length === 0 ? (
            <EmptyState
              title="No Git repositories connected yet"
              description="Connect any Git URL or local repo to keep your service map, draft contracts, and runtime dependencies continuously synced."
              action={
                <button
                  type="button"
                  onClick={() => setRepoModalOpen(true)}
                  className="rounded-md bg-accent px-3.5 py-1.5 text-xs font-semibold text-bg"
                >
                  Connect Git Repo
                </button>
              }
            />
          ) : (
            <div className="divide-y divide-line/70">
              {repos.map((repo) => {
                const summary = repo.last_sync_summary;
                const isSyncing = syncingId === repo.id;
                const syncStatus = isSyncing
                  ? "syncing"
                  : repo.last_sync_error
                    ? "error"
                    : repo.last_synced_at
                      ? "synced"
                      : "pending";

                return (
                  <div
                    key={repo.id}
                    className="flex flex-wrap items-center justify-between gap-4 py-3.5 first:pt-0 last:pb-0"
                  >
                    <div className="min-w-0 space-y-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-mono text-xs font-semibold text-t1">{repo.name}</span>
                        <span className="rounded border border-line bg-bg px-1.5 py-0.5 font-mono text-[10px] text-t2">
                          {repo.default_branch || "main"}
                        </span>
                        <StatusBadge status={syncStatus === "synced" ? "ok" : syncStatus} />
                        {!repo.sync_enabled && (
                          <span className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t3">
                            paused
                          </span>
                        )}
                      </div>
                      <p className="truncate font-mono text-[11px] text-t3">{repo.git_url}</p>
                      <div className="flex flex-wrap items-center gap-3 font-mono text-[10.5px] text-t3">
                        {repo.owner_team_name && <span>Team: {repo.owner_team_name}</span>}
                        {repo.last_synced_commit && (
                          <span>SHA: {repo.last_synced_commit.slice(0, 8)}</span>
                        )}
                        {repo.last_synced_at && (
                          <span>Synced {formatDate(repo.last_synced_at)}</span>
                        )}
                        {summary && (
                          <span className="text-accent">
                            {summary.services_discovered?.length ?? 0} svcs &middot;{" "}
                            {summary.specs_found} specs &middot;{" "}
                            {summary.contracts_published} contracts &middot;{" "}
                            {summary.dependencies_inferred} deps
                          </span>
                        )}
                      </div>
                      {repo.last_sync_error && (
                        <p className="text-[11px] text-red">{repo.last_sync_error}</p>
                      )}
                    </div>

                    <div className="flex shrink-0 items-center gap-2">
                      <button
                        type="button"
                        disabled={isSyncing}
                        onClick={() => syncMut.mutate({ id: repo.id, name: repo.name })}
                        className="inline-flex items-center gap-1.5 rounded-md border border-accent/35 bg-accent-dim px-3 py-1.5 font-mono text-[11px] font-medium text-accent transition-colors hover:bg-accent-mid disabled:opacity-50"
                      >
                        <RefreshIcon className={cn("h-3.5 w-3.5", isSyncing && "animate-spin")} />
                        <span>{isSyncing ? "Syncing..." : "Sync Now"}</span>
                      </button>
                      <button
                        type="button"
                        onClick={() => deleteRepoMut.mutate(repo.id)}
                        className="rounded-md border border-line p-1.5 text-t3 transition-colors hover:border-red/40 hover:bg-red-dim hover:text-red"
                        title="Delete repository"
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
      </section>

      {/* Register Repository Modal (Team Optional!) */}
      <RegisterRepoModal
        open={repoModalOpen}
        onClose={() => setRepoModalOpen(false)}
        teams={teams}
      />
    </div>
  );
}

function ScanGuidance({ result }: { result: DiscoverScanResult }) {
  const report = result.report;
  if (report?.changesets_created) {
    return (
      <Link to="/changesets?status=pending" className="block text-xs text-accent hover:underline">
        Review {report.changesets_created} new {report.changesets_created === 1 ? "ChangeSet" : "ChangeSets"} &rarr;
      </Link>
    );
  }
  if (report?.errors?.length || result.implementation_findings?.some(skipsPublication)) return null;
  if (!hasScanResults(result)) {
    return (
      <p role="status" className="text-xs leading-relaxed text-amber">
        No services or contracts found. Try a project root containing tessera.yaml, an API spec or a service manifest.
        You can also{" "}<Link to="/discovery#otlp" className="text-accent hover:underline">send a test trace</Link>.
      </p>
    );
  }
  return (
    <p role="status" className="text-xs leading-relaxed text-t2">
      {!result.imported ? (
        <>Preview only. Review the results below, then choose Scan &amp; Map to import.</>
      ) : !result.specs?.length ? (
        <>No server contracts detected. Open a mapped service in Nodes and choose Publish Contract to start checking changes.</>
      ) : !result.dependencies?.length ? (
        <>To find callers,{" "}
          <Link to="/discovery#otlp" className="text-accent hover:underline">connect traces</Link> or register dependencies.
        </>
      ) : (
        <>Use Nodes to open a service and verify its operations and callers.</>
      )}
    </p>
  );
}

function ImportErrors({ report, collapsed }: { report?: SyncReport; collapsed?: boolean }) {
  if (!report?.errors?.length) return null;
  const messages = (
    <ul tabIndex={0} aria-label="Import errors" className="mt-1 max-h-40 list-inside list-disc overflow-auto break-words">
      {report.errors.map((message, index) => <li key={index}>{message}</li>)}
    </ul>
  );
  if (collapsed) {
    return (
      <details className="rounded-md bg-amber-dim px-3 py-2 text-xs text-amber">
        <summary className="cursor-pointer font-medium">
          <span role="alert">Import incomplete · {report.errors.length} {report.errors.length === 1 ? "error" : "errors"}</span>
        </summary>
        {messages}
      </details>
    );
  }
  return (
    <div role="alert" className="rounded-md border border-amber/30 bg-amber-dim p-3 text-xs text-amber">
      <p className="font-semibold">Import incomplete</p>
      {messages}
    </div>
  );
}

function InfraResultPanel({
  result,
  emptyMessage,
}: {
  result: InfraDiscoveryResponse;
  emptyMessage: string;
}) {
  const nodes = result.nodes ?? [];
  const edges = result.edges ?? [];
  const warnings = result.warnings ?? [];

  return (
    <div className="space-y-3 rounded-lg border border-line bg-bg p-3.5">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line pb-2 font-mono text-[10.5px]">
        <span className="text-accent">
          {result.source} {result.imported ? "(imported)" : "(preview)"}
        </span>
        <span className="text-t3">
          {nodes.length} node(s) &middot; {edges.length} edge(s)
        </span>
      </div>

      <ImportErrors report={result.report} />
      {warnings.length > 0 && (
        <div className="space-y-1 rounded-md border border-amber/30 bg-amber-dim px-3 py-2 text-[11px] text-amber">
          {warnings.map((w, i) => (
            <p key={i}>{w}</p>
          ))}
        </div>
      )}

      {nodes.length === 0 ? (
        <p className="py-3 text-center text-xs text-t3">{emptyMessage}</p>
      ) : (
        <div className="max-h-56 space-y-1.5 overflow-y-auto pr-0.5">
          {nodes.map((node, i) => {
            const envCount = node.env_vars?.length ?? node.runtime_needs?.env_vars?.length ?? 0;
            const lang = node.language || node.runtime;
            return (
              <div
                key={`${node.name}-${i}`}
                className="rounded-md border border-line/70 bg-bg-raised px-2.5 py-2"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="font-mono text-xs font-semibold text-t1">{node.name}</span>
                    <NodeKindBadge kind={node.kind} />
                    {lang && <LanguageBadge language={lang} />}
                    {node.namespace && (
                      <span className="rounded border border-line bg-bg px-1.5 py-0.5 font-mono text-[9.5px] text-t3">
                        ns:{node.namespace}
                      </span>
                    )}
                  </div>
                  {envCount > 0 && (
                    <span className="font-mono text-[10px] text-t3">
                      {envCount} env var{envCount === 1 ? "" : "s"}
                    </span>
                  )}
                </div>
                {node.image && (
                  <p className="mt-0.5 truncate font-mono text-[10px] text-t3">{node.image}</p>
                )}
              </div>
            );
          })}
        </div>
      )}

      {edges.length > 0 && (
        <div>
          <p className="mb-1 font-mono text-[10px] uppercase tracking-wider text-t3">
            Inferred Connections ({edges.length})
          </p>
          <div className="max-h-32 space-y-1 overflow-y-auto font-mono text-[11px]">
            {edges.map((e, i) => {
              const note = e.evidence || e.reason;
              return (
                <div key={i} className="rounded bg-bg-raised px-2.5 py-1 text-t2">
                  <span className="text-t1">{e.consumer}</span> &rarr;{" "}
                  <span className="text-accent">{e.producer}</span>
                  {note && <span className="ml-2 text-[10px] text-t3">({note})</span>}
                </div>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
}

function RegisterRepoModal({
  open,
  onClose,
  teams,
}: {
  open: boolean;
  onClose: () => void;
  teams: Array<{ id: string; name: string }>;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState("");
  const [gitUrl, setGitUrl] = useState("");
  const [branch, setBranch] = useState("main");
  const [teamId, setTeamId] = useState("");
  const [specPathsRaw, setSpecPathsRaw] = useState("");
  const [pollInterval, setPollInterval] = useState("300");
  const [syncEnabled, setSyncEnabled] = useState(true);
  const [syncNow, setSyncNow] = useState(true);

  const mut = useMutation({
    mutationFn: api.createRepo,
    onSuccess: (repo) => {
      qc.invalidateQueries({ queryKey: ["repos"] });
      qc.invalidateQueries({ queryKey: ["services"] });
      invalidateContracts(qc);
      if (repo.last_sync_error) {
        toast.error("Repository connected with sync errors", repo.last_sync_error);
      } else {
        toast.success("Repository connected", repo.name);
      }
      setName("");
      setGitUrl("");
      setTeamId("");
      setSpecPathsRaw("");
      onClose();
    },
    onError: (err) => toast.error("Failed to connect repo", extractErrorMessage(err)),
  });

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (!name.trim() || !gitUrl.trim()) return;
    const specPaths = specPathsRaw
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    mut.mutate({
      name: name.trim(),
      git_url: gitUrl.trim(),
      default_branch: branch.trim() || "main",
      owner_team_id: teamId || undefined,
      spec_paths: specPaths.length ? specPaths : undefined,
      poll_interval_seconds: Number(pollInterval) || 300,
      sync_enabled: syncEnabled,
      sync_now: syncNow,
    });
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title="Connect Git Repository"
      subtitle="Plug in any Git repository or local git path — teams and YAML configs are optional."
      size="md"
    >
      <form onSubmit={handleSubmit} className="space-y-3.5">
        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Repository Name *
            </label>
            <input
              type="text"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="commerce-monorepo"
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
              required
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Default Branch
            </label>
            <input
              type="text"
              value={branch}
              onChange={(e) => setBranch(e.target.value)}
              placeholder="main"
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            />
          </div>
        </div>

        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Git URL or Local Path *
          </label>
          <input
            type="text"
            value={gitUrl}
            onChange={(e) => setGitUrl(e.target.value)}
            placeholder="https://github.com/acme/commerce-platform.git"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            required
          />
        </div>

        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Owner Team (Optional)
            </label>
            <select
              value={teamId}
              onChange={(e) => setTeamId(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-2 text-xs text-t1"
            >
              <option value="">No team (infer from git / CODEOWNERS)</option>
              {teams.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </select>
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Poll Interval (seconds)
            </label>
            <input
              type="number"
              min={30}
              value={pollInterval}
              onChange={(e) => setPollInterval(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            />
          </div>
        </div>

        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Spec Paths (comma-separated, optional)
          </label>
          <input
            type="text"
            value={specPathsRaw}
            onChange={(e) => setSpecPathsRaw(e.target.value)}
            placeholder="api/openapi.yaml, proto/**/*.proto"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
          />
        </div>

        <div className="flex flex-wrap gap-4">
          <label className="flex items-center gap-2 text-xs text-t2">
            <input
              type="checkbox"
              checked={syncEnabled}
              onChange={(e) => setSyncEnabled(e.target.checked)}
              className="accent-[#5eead4]"
            />
            Enable background polling sync
          </label>
          <label className="flex items-center gap-2 text-xs text-t2">
            <input
              type="checkbox"
              checked={syncNow}
              onChange={(e) => setSyncNow(e.target.checked)}
              className="accent-[#5eead4]"
            />
            Run initial sync immediately
          </label>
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
            {mut.isPending ? "Connecting..." : "Connect Repository"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
