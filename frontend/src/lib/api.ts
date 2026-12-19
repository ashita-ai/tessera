import type { ImpactQuery, ImpactReport } from "./impact";
import type { WatchFile, WatchPreview } from "./operationWatches";
import type * as Types from "./api/types";

export type * from "./api/types";

type AckResponse = Types.AckResponse;
type APIKey = Types.APIKey;
type AuditEvent = Types.AuditEvent;
type BlastRadiusResult = Types.BlastRadiusResult;
type ChangeSet = Types.ChangeSet;
type ChangeSetDetailResponse = Types.ChangeSetDetailResponse;
type CheckResult = Types.CheckResult;
type CompatibilityMode = Types.CompatibilityMode;
type ConsumerReview = Types.ConsumerReview;
type Contract = Types.Contract;
type DependencySource = Types.DependencySource;
type DiffResult = Types.DiffResult;
type DiscoverScanResult = Types.DiscoverScanResult;
type DriftReport = Types.DriftReport;
type ExploreHistory = Types.ExploreHistory;
type ExploreReview = Types.ExploreReview;
type HealthResponse = Types.HealthResponse;
type InfraDiscoveryResponse = Types.InfraDiscoveryResponse;
type NodeKind = Types.NodeKind;
type Protocol = Types.Protocol;
type PublishInput = Types.PublishInput;
type PublishResult = Types.PublishResult;
type RebaseChoices = Types.RebaseChoices;
type RebaseInput = Types.RebaseInput;
type RebasePreview = Types.RebasePreview;
type ReceiptRef = Types.ReceiptRef;
type ReleaseStatus = Types.ReleaseStatus;
type ReleaseTrigger = Types.ReleaseTrigger;
type Repository = Types.Repository;
type SemverMode = Types.SemverMode;
type Service = Types.Service;
type ServiceDependency = Types.ServiceDependency;
type ServiceDetailResponse = Types.ServiceDetailResponse;
type ServiceGraph = Types.ServiceGraph;
type ServiceGuarantees = Types.ServiceGuarantees;
type ServiceInterface = Types.ServiceInterface;
type ServiceTier = Types.ServiceTier;
type SimulateTraceResult = Types.SimulateTraceResult;
type StatsResponse = Types.StatsResponse;
type SyncReport = Types.SyncReport;
type Team = Types.Team;
type WebhookConfig = Types.WebhookConfig;

// The embedded UI keeps credentials in memory only. A late response from
// an earlier session must never sign out a newly authenticated user.
type Access = "anonymous" | "required" | "connected";
let access: Access = "anonymous";
let apiKey = "";
let generation = 0;
const subscribers = new Set<() => void>();

function updateAccess(state: Access, key = "") {
  access = state;
  apiKey = key;
  generation++;
  subscribers.forEach((listener) => listener());
}

export const session = {
  status: () => access,
  subscribe(listener: () => void) {
    subscribers.add(listener);
    return () => { subscribers.delete(listener); };
  },
  disconnect: () => updateAccess("required"),
  async connect(input: string) {
    const key = input.trim();
    if (!key) throw new Error("Enter your API key.");
    // Confirm access without exposing the candidate key to other requests.
    const res = await fetch("/api/v1/stats", {
      headers: { "X-API-Key": key }, redirect: "error", mode: "same-origin", cache: "no-store",
    });
    if (res.status === 401) throw new Error("This key is invalid, revoked or expired.");
    if (res.status === 403) throw new Error("This key needs read access.");
    if (!res.ok) throw new Error("Tessera could not verify your key. Try again.");
    const stats = await res.json();
    if (typeof stats?.services !== "number") throw new Error("Unexpected server response.");
    updateAccess("connected", key);
  },
};

export class ApiError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(message: string, status: number, code?: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

async function req<T>(path: string, init?: RequestInit, responseType?: "text"): Promise<T> {
  const started = generation;
  const protectedPath = path.startsWith("/api/");
  const authenticated = protectedPath && apiKey !== "";
  const res = await fetch(path, {
    ...init,
    headers: {
      "Content-Type": "application/json", ...init?.headers,
      ...(authenticated ? { "X-API-Key": apiKey } : {}),
    },
    ...(authenticated ? { redirect: "error", mode: "same-origin", cache: "no-store" } : {}),
  });
  if (res.status === 401 && protectedPath && started === generation && access !== "required") {
    session.disconnect();
  }
  if (!res.ok) {
    const text = await res.text();
    let msg = text || `HTTP ${res.status}`;
    let code: string | undefined;
    try {
      const parsed = JSON.parse(text);
      if (typeof parsed?.code === "string") code = parsed.code;
      if (parsed && typeof parsed.error === "string") {
        msg = parsed.error;
      }
    } catch {
      // keep raw text
    }
    throw new ApiError(msg, res.status, code);
  }
  if (res.status === 204) {
    return undefined as T;
  }
  if (responseType === "text") {
    return await res.text() as T;
  }
  return res.json();
}

function buildQuery(params: Record<string, string | number | boolean | undefined>): string {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== "") {
      sp.set(k, String(v));
    }
  }
  const s = sp.toString();
  return s ? `?${s}` : "";
}

function localPost(signal: AbortSignal, sessionId: string): RequestInit {
  return { method: "POST", signal, cache: "no-store", headers: { "X-Tessera-Session": sessionId } };
}

// Explore permits one local comparison at a time. A review opened while
// a trace is pending should wait for it. Never replay a failed request.
const localChecks = new Map<string, Promise<void>>();
function localCheck<T>(session: string, signal: AbortSignal, run: () => Promise<T>): Promise<T> {
  const pending = localChecks.get(session);
  const result = pending ? pending.then(() => {
    signal.throwIfAborted();
    return run();
  }) : run();
  const clear = () => {
    if (localChecks.get(session) === done) localChecks.delete(session);
  };
  const done = result.then(clear, clear);
  localChecks.set(session, done);
  return result;
}


export const api = {
  // Health & Stats
  health: () => req<HealthResponse>("/healthz"),
  exploreScan: (signal?: AbortSignal) => req<DiscoverScanResult>("/api/v1/explore/scan", { signal, cache: "no-store" }),
  exploreImpact: (input: ImpactQuery, signal: AbortSignal, sessionId: string) =>
    localCheck(sessionId, signal, () => req<ImpactReport>("/api/v1/explore/impact", {
      ...localPost(signal, sessionId), body: JSON.stringify(input),
    })),
  exploreWatches: (input: WatchFile, signal: AbortSignal, sessionId: string) =>
    localCheck(sessionId, signal, () => req<WatchPreview>("/api/v1/explore/watches", {
      ...localPost(signal, sessionId), body: JSON.stringify(input),
    })),
  exploreFreeze: (signal: AbortSignal, sessionId: string) =>
    localCheck(sessionId, signal, () => req<ExploreReview>("/api/v1/explore/review?freeze=true", localPost(signal, sessionId))),
  exploreHistory: (signal: AbortSignal, sessionId: string) =>
    localCheck(sessionId, signal, () => req<ExploreHistory>("/api/v1/explore/history", localPost(signal, sessionId))),
  exploreReview: (signal: AbortSignal, sessionId: string, routes = false, history?: string) =>
    localCheck(sessionId, signal, () => req<ExploreReview>(`/api/v1/explore/review${buildQuery({ history, routes: routes || undefined })}`, localPost(signal, sessionId))),
  stats: () => req<StatsResponse>("/api/v1/stats"),

  // Teams
  listTeams: () => req<{ teams: Team[] }>("/api/v1/teams"),
  createTeam: (body: { name: string; slug?: string; slack_channel?: string; slack_webhook_url?: string }) =>
    req<Team>("/api/v1/teams", { method: "POST", body: JSON.stringify(body) }),
  updateTeam: (id: string, body: { name?: string; slack_channel?: string; slack_webhook_url?: string }) =>
    req<Team>(`/api/v1/teams/${encodeURIComponent(id)}`, { method: "PATCH", body: JSON.stringify(body) }),

  // Services
  listServices: (params?: { team_id?: string; environment?: string; kind?: NodeKind; q?: string; limit?: number; offset?: number }, signal?: AbortSignal) =>
    req<{ services: Service[] }>(`/api/v1/services${buildQuery(params ?? {})}`, { signal }),
  createService: (body: {
    name: string;
    display_name?: string;
    description?: string;
    environment?: string;
    owner_team_id?: string;
    kind?: NodeKind;
    language?: string;
    repo_url?: string;
    repo_path?: string;
    otel_service_name?: string;
    tier?: ServiceTier;
    tags?: string[];
  }) => req<Service>("/api/v1/services", { method: "POST", body: JSON.stringify(body) }),
  getService: (id: string) => req<ServiceDetailResponse>(`/api/v1/services/${encodeURIComponent(id)}`),
  updateService: (
    id: string,
    body: {
      display_name?: string;
      description?: string;
      owner_team_id?: string;
      kind?: NodeKind;
      language?: string;
      repo_url?: string;
      repo_path?: string;
      otel_service_name?: string;
      tier?: ServiceTier;
      tags?: string[];
    },
  ) => req<Service>(`/api/v1/services/${encodeURIComponent(id)}`, { method: "PATCH", body: JSON.stringify(body) }),
  deleteService: (id: string) =>
    req<void>(`/api/v1/services/${encodeURIComponent(id)}`, { method: "DELETE" }),

  // Interfaces & Contracts
  listInterfaces: (serviceId: string) =>
    req<{ interfaces: ServiceInterface[] }>(`/api/v1/services/${encodeURIComponent(serviceId)}/interfaces`),
  createInterface: (
    serviceId: string,
    body: {
      name: string;
      protocol: Protocol;
      description?: string;
      compatibility_mode?: CompatibilityMode;
      semver_mode?: SemverMode;
      base_path?: string;
    },
  ) =>
    req<ServiceInterface>(`/api/v1/services/${encodeURIComponent(serviceId)}/interfaces`, {
      method: "POST",
      body: JSON.stringify(body),
    }),
  listContracts: (interfaceId: string) =>
    req<{ contracts: Contract[] }>(`/api/v1/interfaces/${encodeURIComponent(interfaceId)}/contracts`),
  getContract: (contractId: string) =>
    req<Contract>(`/api/v1/contracts/${encodeURIComponent(contractId)}`),
  checkService: (serviceId: string, body: PublishInput) =>
    req<CheckResult>(`/api/v1/services/${encodeURIComponent(serviceId)}/check`, {
      method: "POST",
      body: JSON.stringify(body),
    }),
  publishService: (serviceId: string, body: PublishInput) =>
    req<PublishResult>(`/api/v1/services/${encodeURIComponent(serviceId)}/publish`, {
      method: "POST",
      body: JSON.stringify(body),
    }),
  diffSpecs: (body: {
    protocol: Protocol;
    old_spec: string;
    new_spec: string;
    compatibility_mode?: CompatibilityMode;
    old_guarantees?: ServiceGuarantees;
    new_guarantees?: ServiceGuarantees;
  }) => req<DiffResult>("/api/v1/diff", { method: "POST", body: JSON.stringify(body) }),

  // Topology & Dependencies
  topology: (params?: { team_id?: string; environment?: string }) =>
    req<ServiceGraph>(`/api/v1/topology${buildQuery(params ?? {})}`),
  blastRadius: (serviceId: string, params?: { operation?: string; depth?: number }) =>
    req<BlastRadiusResult>(`/api/v1/topology/blast-radius/${encodeURIComponent(serviceId)}${buildQuery(params ?? {})}`),
  drift: (params?: { service_id?: string }) =>
    req<DriftReport>(`/api/v1/topology/drift${buildQuery(params ?? {})}`),
  listDependencies: (params?: { consumer_service_id?: string; producer_service_id?: string }) =>
    req<{ dependencies: ServiceDependency[] }>(`/api/v1/dependencies${buildQuery(params ?? {})}`),
  upsertDependency: (body: {
    expected_updated_at?: string;
    consumer_service_id: string;
    producer_service_id: string;
    interface_id?: string;
    operation_key?: string;
    used_fields?: string[];
    source?: DependencySource;
    pinned_version?: string;
  }) => req<ServiceDependency>("/api/v1/dependencies", { method: "POST", body: JSON.stringify(body) }),
  setReleaseCondition: ({ id, ...body }: { id: string; expected_updated_at: string; trigger: ReleaseTrigger | "off" }) =>
    req<ServiceDependency>(`/api/v1/dependencies/${encodeURIComponent(id)}/release-condition`, {
      method: "POST", body: JSON.stringify(body),
    }),
  deleteDependency: ({ id, updated_at }: Pick<ServiceDependency, "id" | "updated_at">) =>
    req<void>(`/api/v1/dependencies/${encodeURIComponent(id)}${buildQuery({ expected_updated_at: updated_at })}`, { method: "DELETE" }),

  // Auto-Discovery & Repositories
  listRepos: () => req<{ repos: Repository[] }>("/api/v1/repos"),
  createRepo: (body: {
    name: string;
    git_url: string;
    default_branch?: string;
    owner_team_id?: string;
    spec_paths?: string[];
    poll_interval_seconds?: number;
    sync_enabled?: boolean;
    sync_now?: boolean;
  }) => req<Repository>("/api/v1/repos", { method: "POST", body: JSON.stringify(body) }),
  updateRepo: (
    id: string,
    body: {
      name?: string;
      git_url?: string;
      default_branch?: string;
      owner_team_id?: string;
      spec_paths?: string[];
      poll_interval_seconds?: number;
      sync_enabled?: boolean;
    },
  ) => req<Repository>(`/api/v1/repos/${encodeURIComponent(id)}`, { method: "PATCH", body: JSON.stringify(body) }),
  deleteRepo: (id: string) => req<void>(`/api/v1/repos/${encodeURIComponent(id)}`, { method: "DELETE" }),
  syncRepo: (id: string) => req<SyncReport>(`/api/v1/repos/${encodeURIComponent(id)}/sync`, { method: "POST" }),
  discoverScan: (body: {
    path: string;
    owner_team_id?: string;
    auto_import: boolean;
    synthesize_contracts?: boolean;
  }) => req<DiscoverScanResult>("/api/v1/discover/scan", { method: "POST", body: JSON.stringify(body) }),
  discoverDocker: (autoImport: boolean) =>
    req<InfraDiscoveryResponse>("/api/v1/discover/docker", {
      method: "POST",
      body: JSON.stringify({ auto_import: autoImport }),
    }),
  discoverK8s: (body: { namespace?: string; context?: string; auto_import: boolean }) =>
    req<InfraDiscoveryResponse>("/api/v1/discover/k8s", {
      method: "POST",
      body: JSON.stringify(body),
    }),
  promoteEdge: (body: {
    consumer_service_id: string;
    producer_service_id: string;
    interface_id?: string;
    operation_key?: string;
    used_fields?: string[];
  }) => req<ServiceDependency>("/api/v1/discover/promote-edge", { method: "POST", body: JSON.stringify(body) }),
  simulateTrace: (body: {
    kind: NodeKind;
    consumer_service: string;
    producer_service: string;
    operation: string;
    latency_ms?: number;
    status_code?: number;
    protocol?: Protocol;
  }) => req<SimulateTraceResult>("/api/v1/discover/simulate-trace", { method: "POST", body: JSON.stringify(body) }),

  // ChangeSets
  listChangeSets: (params?: { service_id?: string; participant_id?: string; status?: string; q?: string; limit?: number; offset?: number }) =>
    req<{ changesets: ChangeSet[] }>(`/api/v1/changesets${buildQuery(params ?? {})}`),
  // Keep the original export for offline checks, including large integers and escapes.
  getReceipt: (id: string) => req<string>(`/api/v1/releases/${encodeURIComponent(id)}`, {}, "text"),
  getContractReceipt: (id: string) => req<string>(`/api/v1/contracts/${encodeURIComponent(id)}/release`, {}, "text"),
  getReleaseStatus: (id: string) => req<ReleaseStatus>(`/api/v1/contracts/${encodeURIComponent(id)}/release-status`, { cache: "no-store" }),
  getChangeSet: (id: string) => req<ChangeSetDetailResponse>(`/api/v1/changesets/${encodeURIComponent(id)}`),
  getConsumerReview: (id: string, consumer: string) =>
    req<ConsumerReview>(`/api/v1/changesets/${encodeURIComponent(id)}/consumers/${encodeURIComponent(consumer)}?view=editor`, { cache: "no-store" }),
  acknowledgeChangeSet: (
    id: string,
    body: {
      consumer_service_id: string;
      expected_acknowledgment_id: string;
      response: AckResponse;
      actor?: string;
      notes?: string;
      migration_deadline?: string;
    },
    brief = false,
  ) =>
    req<{ changeset: Pick<ChangeSet, "id" | "status">; acknowledgment_id: string }>(
      `/api/v1/changesets/${encodeURIComponent(id)}/acknowledge` + (brief ? "?view=brief" : ""),
      { method: "POST", body: JSON.stringify({ actor: "web-ui", ...body }) },
    ),
  finalizeChangeSet: (id: string, token: string) =>
    req<{ changeset: ChangeSet; publication_receipt: ReceiptRef }>(
      `/api/v1/changesets/${encodeURIComponent(id)}/finalize`,
      { method: "POST", body: JSON.stringify({ actor: "web-ui", finalization_token: token }) },
    ),
  forcePublishChangeSet: (id: string, body: { reason: string; actor?: string }) =>
    req<{ changeset: ChangeSet; published_contracts?: Contract[] }>(
      `/api/v1/changesets/${encodeURIComponent(id)}/force-publish`,
      { method: "POST", body: JSON.stringify({ actor: "web-ui", ...body }) },
    ),
  withdrawChangeSet: (id: string, actor = "web-ui") =>
    req<ChangeSet>(`/api/v1/changesets/${encodeURIComponent(id)}/withdraw`, {
      method: "POST",
      body: JSON.stringify({ actor }),
    }),
  refreshChangeSet: (id: string) =>
    req<{ changeset: ChangeSet }>(`/api/v1/changesets/${encodeURIComponent(id)}/refresh`, {
      method: "POST",
      body: JSON.stringify({ actor: "web-ui" }),
    }),
  previewRebase: (id: string, choices?: RebaseChoices) =>
    req<RebasePreview>(`/api/v1/changesets/${encodeURIComponent(id)}/rebase/preview`, {
      method: "POST",
      body: JSON.stringify({ choices }),
    }),
  rebaseChangeSet: (id: string, { choices, rebase_token }: RebaseInput) =>
    req<{ changeset: ChangeSet }>(`/api/v1/changesets/${encodeURIComponent(id)}/rebase`, {
      method: "POST",
      body: JSON.stringify({ actor: "web-ui", choices, rebase_token }),
    }),

  // Audit, API Keys, Webhooks
  listAudit: (params?: { entity_type?: string; entity_id?: string; action?: string; limit?: number; offset?: number }) =>
    req<{ events: AuditEvent[] }>(`/api/v1/audit${buildQuery({ limit: 100, ...params })}`),
  listAPIKeys: (teamId?: string) =>
    req<{ api_keys: APIKey[] }>(`/api/v1/api-keys${buildQuery({ team_id: teamId })}`),
  createAPIKey: (body: {
    name: string;
    team_id: string;
    scopes: string[];
    agent_name?: string;
    agent_framework?: string;
  }) => req<{ api_key: APIKey; token: string }>("/api/v1/api-keys", { method: "POST", body: JSON.stringify(body) }),
  revokeAPIKey: (id: string) =>
    req<void>(`/api/v1/api-keys/${encodeURIComponent(id)}`, { method: "DELETE" }),
  listWebhooks: (teamId?: string) =>
    req<{ webhooks: WebhookConfig[] }>(`/api/v1/webhooks${buildQuery({ team_id: teamId })}`),
  createWebhook: (body: {
    team_id?: string;
    kind: "webhook" | "slack";
    url: string;
    secret?: string;
    events: string[];
    enabled?: boolean;
  }) => req<WebhookConfig>("/api/v1/webhooks", { method: "POST", body: JSON.stringify(body) }),
  deleteWebhook: (id: string) =>
    req<void>(`/api/v1/webhooks/${encodeURIComponent(id)}`, { method: "DELETE" }),
};

// The service catalog filters tags, maintainers and runtime metadata locally.
// Page through the server so those filters also see services past the first page.
export async function loadServiceCatalog({ signal }: { signal: AbortSignal }) {
  const services = new Map<string, Service>();
  const limit = 300;
  for (let offset = 0; ; offset += limit) {
    signal.throwIfAborted();
    const page = await api.listServices({ limit, offset }, signal);
    const size = services.size;
    for (const service of page.services) services.set(service.id, service);
    if (page.services.length < limit) return { services: Array.from(services.values()) };
    if (services.size === size) throw new Error("The server repeated a service page. Reload the catalog.");
  }
}
