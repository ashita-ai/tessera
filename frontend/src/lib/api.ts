import type { GoResponseKey, ImpactQuery, ImpactReport, ResponseRead } from "./impact";
import type { WatchFile, WatchPreview } from "./operationWatches";

export type Protocol = "openapi" | "grpc" | "graphql" | "asyncapi" | "json_schema";
export type NodeKind = "service" | "database" | "queue" | "external";
export type CompatibilityMode = "backward" | "forward" | "full" | "none";
export type SemverMode = "auto" | "suggest" | "enforce";
export type ServiceTier = "critical" | "standard" | "internal";
export type ChangeSetStatus = "pending" | "approved" | "published" | "rejected" | "withdrawn" | "expired";
export type AckResponse = "approved" | "ready" | "migrating" | "blocked";
export type ChangeSeverity = "breaking" | "warning" | "info";
export type DependencySource = "declared" | "otlp" | "static";
export type DriftFindingKind =
  | "shadow_operation"
  | "zombie_operation"
  | "undeclared_consumer"
  | "stale_dependency"
  | "slo_breach";

export interface ExploreSession {
  session_id?: string;
  review_base?: string;
  review_head?: string;
  route_match_count?: number;
  unmatched_routes?: number;
  called_unmatched_routes?: number;
  source: "repository" | "kubernetes" | "workspace";
  name: string;
  inputs?: string[];
  services: number;
  contracts: number;
  dependencies: number;
  warnings?: string[];
}

export interface ExploreReviewCaller {
  consumer: string;
  producer: string;
  operation_key: string;
  source: string;
  evidence?: string;
}

export interface ExploreReviewFile {
  unresolved_reference?: { side: "baseline" | "candidate"; lines: number[]; omitted?: number };
  partial_review?: {
    reason?: "unresolved_schema";
    excluded_paths: number;
    hints: { rule: string; operation: string; field_path?: string; summary: string; suggested_test?: string }[];
    omitted_hints?: number;
  };
  path: string;
  diff?: DiffResult;
  error?: string;
  callers?: ExploreReviewCaller[];
  caller_note?: string;
}

interface RouteMove {
  route: string;
  registration: string;
  base_handler: { name: string; file: string; start: number; end: number };
  target_handler: { name: string; file: string; start: number; end: number };
}

export interface ExploreReviewRoute {
  possible_move?: RouteMove;
  test_references?: string[];
  probes?: { kind: string; location: string; workload?: string; namespace?: string; chart?: string }[];
  guidance?: string;
  service_name: string;
  route: string;
  location: string;
  operation?: string;
  spec_path?: string;
  callers?: ExploreReviewCaller[];
}

export interface NewResponseRead {
  consumer: string;
  call: string;
  possible_read: ResponseRead;
  key: GoResponseKey;
}

export interface ResponseMapChange {
  new_reads?: NewResponseRead[];
  service_name: string;
  route: string;
  registration: string;
  base: string;
  target?: string;
  unresolved?: boolean;
  removed?: GoResponseKey[];
  changed_types?: (GoResponseKey & { json_type: string; target_type: string; target: string })[];
  made_optional?: (GoResponseKey & { target: string })[];
  callers?: ExploreReviewCaller[];
}

export interface GoJSONCall {
  role: "handler" | "response";
  operation: string;
  producer: string;
  consumer?: string;
  call?: string;
  registration?: string;
  decode: string;
}

export interface GoJSONChange {
  calls?: GoJSONCall[];
  package: string;
  type: string;
  field: string;
  location?: string;
  previous_location: string;
  before_shape?: string;
  after_shape?: string;
  uses?: { location: string; kind: string; symbol?: string; helper?: string; request?: string; strict_at?: string }[];
}

export interface GoJSONGroup {
  kind: "renamed" | "removed" | "ignored" | "shape_changed" | "strict_addition";
  before: string;
  after?: string;
  candidate?: boolean;
  changes: GoJSONChange[];
  example?: { direction?: "new_to_old" | "old_to_new"; payload: string; outcome: "unknown_key_ignored" | "incompatible_type" | "strict_unknown_key" };
}

export interface GoJSONScan {
  packages: number;
  groups: GoJSONGroup[];
  issues: {
    location: string;
    message: string;
    removed_tags?: {
      key: string; symbol: string; base: string;
      embedded?: { embedding: string; symbol: string; declaration: string };
    }[];
    codecs?: { method: string; base?: string; target?: string; changed: boolean; ambiguous?: boolean }[];
  }[];
  error?: string;
}

export interface ReviewBrief {
  breaking_rules?: Array<{ rule: string; count: number; finding_id: string }>;
  other_breaking_rules?: number;
  freeze?: boolean;
  gate: "pass" | "fail";
  gate_reason?: string;
  base_commit: string;
  head_commit?: string;
  status: "breaking" | "incomplete" | "needs_review" | "no_findings";
  coverage: { route_check: string };
  next_action: string;
  findings: Array<{
    id: string;
    kind: string;
    possible_move?: RouteMove;
    unresolved_reference?: ExploreReviewFile["unresolved_reference"];
    partial_review?: ExploreReviewFile["partial_review"];
    summary: string;
    operation?: string;
    path?: string;
    evidence?: Array<{ operation?: string; consumer?: string; producer?: string; decode?: string; call?: string; possible_read?: ResponseRead; candidate_read?: NewResponseRead; registration?: string }>;
  }>;
}

export interface ErrorBranch {
  error_symbol: string;
  writer: string;
  line: number;
  status_line: number;
  status_argument: number;
}

export interface ExploreReview {
  shared_component_gaps?: { path: string; referring_contracts: number; example_reference: string }[];
  brief?: ReviewBrief;
  base: string;
  base_commit: string;
  head_commit?: string;
  files: ExploreReviewFile[];
  breaking_count: number;
  invalid_count: number;
  caller_scan?: { commit: string; summary: string; error?: string };
  wire_scan?: GoJSONScan;
  route_scan?: {
    commit: string;
    summary: string;
    removed: ExploreReviewRoute[];
    new_route_calls?: { producer: string; operation: string; consumer: string; call: string; registration: string }[];
    response_maps?: ResponseMapChange[];
    go_error_branches?: { service_name: string; route: string; file: string; before?: ErrorBranch; after?: ErrorBranch }[];
    go_handlers_compared?: number;
    go_error_branches_skipped?: boolean;
    error?: string;
  };
}

export interface HistoryEntry {
  shared_component_gaps?: number;
  missing_registrations?: number;
  removed_response_keys?: number;
  changed_response_types?: number;
  response_keys_made_optional?: number;
  new_route_calls?: number;
  go_error_branch_changes?: number;
  new_response_reads?: number;
  response_maps_unresolved?: number;
  head_commit: string;
  base_commit: string;
  committed_at: string;
  breaking_count: number;
  invalid_count: number;
  warning_count?: number;
  example?: { finding_id: string; rule: string; operation?: string; field_path?: string };
  partial_hint_count?: number;
  contract_count: number;
  wire_count: number;
  wire_issue_count: number;
  summary: string;
  error?: string;
}

export interface ExploreHistory {
  route_search?: { candidate_pairs: number; checked_pairs: number; limited: boolean };
  head_commit: string;
  compared_count: number;
  incomplete_count: number;
  truncated: boolean;
  entries: HistoryEntry[];
}

export interface HealthResponse {
  status: string;
  version: string;
  dialect: string;
  explore?: ExploreSession;
}

export interface StatsResponse {
  teams: number;
  services: number;
  interfaces: number;
  contracts: number;
  active_contracts?: number;
  repos: number;
  pending_changesets: number;
  drift_findings: number;
  observed_calls: number;
  dependencies: number;
}

export interface Team {
  id: string;
  name: string;
  slug: string;
  slack_channel?: string;
  has_slack_webhook?: boolean;
  metadata?: Record<string, unknown>;
  created_at?: string;
  updated_at?: string;
}

export interface RuntimeNeeds {
  env_vars?: string[];
  databases?: string[];
  queues?: string[];
  external_apis?: string[];
  inferred_owners?: string[];
  exposed_routes?: string[];
  route_locations?: Record<string, string>;
}

export interface Service {
  id: string;
  name: string;
  display_name?: string;
  description?: string;
  environment: string;
  owner_team_id?: string;
  owner_team_name?: string;
  kind?: NodeKind;
  language?: string;
  runtime_needs?: RuntimeNeeds;
  repo_url?: string;
  repo_path?: string;
  otel_service_name: string;
  tier: ServiceTier;
  tags?: string[];
  metadata?: Record<string, unknown>;
  created_at?: string;
  updated_at?: string;
}

export interface ServiceGuarantees {
  latency_p99_ms?: number;
  latency_p95_ms?: number;
  availability_pct?: number;
  rate_limit_rps?: number;
  auth_scheme?: string;
  idempotent?: boolean;
  deprecation_days?: number;
  max_error_rate_pct?: number;
  custom?: Record<string, unknown>;
}

export interface Operation {
  key: string;
  method: string;
  path: string;
  summary?: string;
  deprecated?: boolean;
  request_fields?: string[];
  response_fields?: string[];
  status_codes?: string[];
  auth_required?: boolean;
}

export interface Contract {
  id: string;
  interface_id: string;
  service_id?: string;
  version: string;
  protocol: Protocol;
  raw_spec: string;
  spec_hash?: string;
  operations: Operation[];
  guarantees?: ServiceGuarantees;
  status: string;
  published_by_team?: string;
  published_by?: string;
  commit_sha?: string;
  published_at: string;
}

export interface ServiceInterface {
  id: string;
  service_id: string;
  name: string;
  protocol: Protocol;
  description?: string;
  compatibility_mode: CompatibilityMode;
  semver_mode?: SemverMode;
  base_path?: string;
  active_contract_id?: string;
  active_contract?: Contract;
  created_at?: string;
  updated_at?: string;
}

export type ReleaseTrigger = "operation_change" | "interface_change" | "signed_operation_change" | "signed_interface_change";

export interface ReleaseCondition {
  id: string;
  trigger: ReleaseTrigger;
  verification_key?: string;
}

export interface ServiceDependency {
  release_condition?: ReleaseCondition;
  id: string;
  consumer_service_id: string;
  producer_service_id: string;
  consumer_service_name?: string;
  producer_service_name?: string;
  interface_id?: string;
  interface_name?: string;
  call_site?: string;
  declaration_id?: string;
  contract_operation_key?: string;
  promotion_issue?: string;
  operation_key: string;
  used_fields?: string[];
  source: DependencySource;
  status: string;
  pinned_version?: string;
  call_count: number;
  error_count: number;
  latency_p50_ms: number;
  latency_p95_ms: number;
  latency_p99_ms: number;
  confidence: number;
  first_seen_at?: string;
  last_seen_at?: string;
  created_at?: string;
  updated_at?: string;
}

export interface ObservedOperation {
  id?: string;
  service_id?: string;
  protocol: Protocol;
  operation_key: string;
  call_count: number;
  error_count: number;
  latency_p50_ms?: number;
  latency_p95_ms?: number;
  latency_p99_ms: number;
  first_seen_at?: string;
  last_seen_at?: string;
}

export interface ServiceDetailResponse {
  service: Service;
  interfaces: ServiceInterface[];
  upstream: ServiceDependency[];
  downstream: ServiceDependency[];
  observed_operations: ObservedOperation[];
}

export interface GraphNode {
  service_aliases?: string[];
  id: string;
  name: string;
  display_name?: string;
  environment: string;
  team_id?: string;
  team_name?: string;
  kind?: NodeKind;
  language?: string;
  repo_url?: string;
  repo_path?: string;
  inferred_owners?: string[];
  needs_count?: number;
  tier: ServiceTier;
  protocols: Protocol[];
  interface_count: number;
  operation_count: number;
  consumer_count?: number;
  dependency_count?: number;
  incoming_op_count?: number;
  exposed_route_count?: number;
  workflow_count?: number;
  topic_count?: number;
  observed_calls: number;
  observed_errors: number;
  has_pending_breaking: boolean;
  has_drift?: boolean;
  tags?: string[];
}

export interface OperationEdgeStat {
  operation_key: string;
  source: string;
  interface_id?: string;
  undeclared?: boolean;
  call_site?: string;
  call_count: number;
  error_count: number;
  latency_p99_ms: number;
}

export interface GraphEdge {
  consumer_id: string;
  consumer_name: string;
  producer_id: string;
  producer_name: string;
  sources: string[];
  operations: OperationEdgeStat[];
  total_calls: number;
  total_errors: number;
  max_latency_p99_ms: number;
  undeclared: boolean;
  cross_repo?: boolean;
}

export interface ServiceGraph {
  nodes: GraphNode[];
  edges: GraphEdge[];
}

export interface BlastRadiusHop {
  service_id: string;
  service_name: string;
  owner_team_id: string;
  owner_team_name: string;
  repo_url?: string;
  repo_path?: string;
  environment?: string;
  depth: number;
  via_service_id: string;
  operations: string[];
  call_sites?: string[];
  sources?: string[];
  observed_calls: number;
}

export interface BlastRadiusResult {
  source_service_id: string;
  source_service_name: string;
  operation_filter?: string;
  impacted_services: BlastRadiusHop[];
  total_services: number;
  total_teams: number;
  total_observed_calls: number;
}

export interface DiffChange {
  affected_operations?: string[];
  locations?: { operation: string; path: string }[];
  code: string;
  operation?: string;
  path: string;
  direction?: string;
  severity: ChangeSeverity;
  message: string;
  old_value?: string;
  new_value?: string;
  excluded_keys?: Record<number, string[]>;
  field_path?: string;
  suggestion?: string;
}

export interface DiffResult {
  protocol: Protocol;
  is_breaking: boolean;
  change_type: string;
  changes: DiffChange[];
  breaking_count: number;
  warning_count: number;
  info_count: number;
  summary: string;
}

export interface InterfaceChange {
  compatibility_mode?: CompatibilityMode;
  interface_id?: string;
  interface_name: string;
  protocol: Protocol;
  current_version?: string;
  proposed_version: string;
  raw_spec?: string;
  guarantees?: ServiceGuarantees;
  diff: DiffResult;
}

export interface MigrationStep {
  needs_usage_check?: boolean;
  call_site?: string;
  interface_name: string;
  operation: string;
  code: string;
  path: string;
  field_path?: string;
  message: string;
  action: string;
}

export interface AffectedService {
  requirements?: Array<ReleaseCondition & {
    dependency_id: string;
    interface_id: string;
    interface_name: string;
    operation: string;
    used_fields?: string[];
  }>;
  service_id: string;
  service_name: string;
  owner_team_id?: string;
  owner_team_name: string;
  affected_operations: string[];
  observed_calls: number;
  dependency_sources?: string[];
  blocking: boolean;
  reason?: string;
  migration_steps?: MigrationStep[];
}

export interface ChangeSet {
  id: string;
  service_id: string;
  service_name: string;
  title: string;
  description?: string;
  source_ref?: string;
  commit_sha?: string;
  status: ChangeSetStatus;
  change_type: string;
  proposed_by_team_id?: string;
  proposed_by_actor?: string;
  changes: InterfaceChange[];
  affected_services: AffectedService[];
  force_published?: boolean;
  force_reason?: string;
  created_at: string;
  updated_at?: string;
  resolved_at?: string;
  expires_at?: string;
}

export interface Acknowledgment {
  id: string;
  changeset_id: string;
  consumer_service_id: string;
  consumer_team_id: string;
  response: AckResponse;
  actor?: string;
  migration_deadline?: string;
  notes?: string;
  responded_at: string;
}

export interface ReviewDifference {
  kind: "added" | "removed" | "changed" | "baseline";
  name: string;
  summary: string;
}

export interface ReviewAction {
  finalization_token?: string;
  kind: string;
  attention: "mechanical" | "owner_judgment" | "none";
  service_name?: string;
  owner_team_name?: string;
  question?: string;
  verification?: string;
  step?: MigrationStep;
  other_outstanding_consumers: number;
  path: string;
}

export interface ReceiptRef {
  id: string;
  sha256: string;
}

export interface ConsumerReview {
  changeset_id: string;
  status: ChangeSetStatus;
  producer_id: string;
  producer: string;
  consumer_id: string;
  consumer: string;
  commit_sha?: string;
  proposal_receipt?: ReceiptRef;
  replacement_changeset_id?: string;
  state: string;
  conflict_code?: string;
  coverage_gap_count?: number;
  previous_response_id?: string;
  response?: AckResponse;
  saved_response?: Acknowledgment;
  approval_can_publish: boolean;
  supports_ready?: boolean;
  producer_confirmation_required?: boolean;
  next_action: ReviewAction;
  impact?: AffectedService;
}

export interface ReleaseHold {
  code: string;
  interface_id?: string;
  active_contract_id?: string;
  consumer_id?: string;
  consumer?: string;
  operation?: string;
  source?: string;
  call_site?: string;
  field?: string;
  condition_id?: string;
}

export interface ReleaseStatus {
  receipt: ReceiptRef;
  contract_id: string;
  service_id: string;
  environment: string;
  decision: string;
  interfaces: number;
  current: boolean;
  reassessed: boolean;
  required: number;
  has_observed_traffic: boolean;
  checked_at: string;
  holds: ReleaseHold[];
}

export interface ChangeSetDetailResponse {
  supports_ready?: boolean;
  proposal_receipt?: ReceiptRef;
  publication_receipt?: ReceiptRef;
  next_action?: ReviewAction;
  changeset: ChangeSet;
  acknowledgments: Acknowledgment[];
  replaces_changeset_id?: string;
  replacement_changeset_id?: string;
  coverage_gaps?: string[];
  conflict?: { code: string; message: string; details?: ReviewDifference[] };
}

export interface InterfaceSubmission {
  expected_contract_id?: string;
  interface_name: string;
  protocol: Protocol;
  raw_spec: string;
  version?: string;
  compatibility_mode?: CompatibilityMode;
  guarantees?: ServiceGuarantees;
}

export interface PublishInput {
  check_token?: string;
  title?: string;
  description?: string;
  source_ref?: string;
  commit_sha?: string;
  actor?: string;
  actor_type?: string;
  force?: boolean;
  force_reason?: string;
  interfaces: InterfaceSubmission[];
}

export interface CheckResult {
  check_token?: string;
  missing_baselines?: string[];
  coverage_gaps?: string[];
  service_id: string;
  service_name: string;
  safe_to_ship: boolean;
  requires_proposal: boolean;
  change_type: string;
  changes: InterfaceChange[];
  affected_services: AffectedService[];
  summary: string;
}

export interface RebaseOverlap {
  path: string;
  // YAML fragments are strings, including explicit YAML null. A missing
  // property is represented by a JSON null in the preview.
  base: string | null;
  active: string | null;
  proposed: string | null;
}

export interface RebaseConflict {
  interface_name: string;
  message: string;
  active_contract_id?: string;
  overlaps?: RebaseOverlap[];
}

export type RebaseValue = "active" | "proposed";
export type RebaseChoices = Record<string, {
  active_contract_id: string;
  paths: Record<string, RebaseValue>;
}>;

export interface RebasePreview {
  status: "conflict" | "ready" | "already_applied" | "resubmit";
  summary: string;
  conflicts?: RebaseConflict[];
  check?: CheckResult;
  rebase_token?: string;
}

export interface RebaseInput {
  choices: RebaseChoices;
  rebase_token: string;
}

export interface PublishResult {
  action: "published" | "proposal_created" | "proposal_existing" | "no_change" | "force_published";
  contracts?: Contract[];
  changeset?: ChangeSet;
  affected_services?: AffectedService[];
  summary: string;
}

export interface DriftFinding {
  kind: DriftFindingKind;
  severity: ChangeSeverity;
  service_id: string;
  service_name: string;
  consumer_service_id?: string;
  consumer_name?: string;
  interface_id?: string;
  interface_name?: string;
  promotion_issue?: string;
  operation_key?: string;
  observed_calls?: number;
  observed_p99_ms?: number;
  expected_p99_ms?: number;
  message: string;
}

export interface DriftReport {
  generated_at: string;
  service_id?: string;
  findings: DriftFinding[];
  counts: Record<string, number>;
}

export interface SyncReport {
  repo_id?: string;
  repo_name?: string;
  commit_sha?: string;
  services_discovered: string[];
  specs_found: number;
  contracts_published: number;
  changesets_created: number;
  dependencies_inferred: number;
  codeowners_found: number;
  errors?: string[];
  synced_at?: string;
}

export interface Repository {
  id: string;
  name: string;
  git_url: string;
  default_branch: string;
  owner_team_id?: string;
  owner_team_name?: string;
  spec_paths?: string[];
  poll_interval_seconds?: number;
  sync_enabled: boolean;
  last_synced_commit?: string;
  last_synced_at?: string;
  last_sync_error?: string;
  last_sync_summary?: SyncReport;
  created_at?: string;
  updated_at?: string;
}

export interface DiscoveredService {
  service_aliases?: string[];
  name: string;
  root_path?: string;
  source: string;
  kind?: NodeKind;
  language?: string;
  interfaces?: string[];
  dependencies?: string[];
  env_vars?: string[];
  databases?: string[];
  queues?: string[];
  external_apis?: string[];
  inferred_owners?: string[];
  exposed_routes?: string[];
  runtime_needs?: RuntimeNeeds;
}

export interface InfraDiscoveryNode {
  name: string;
  kind: NodeKind;
  language?: string;
  runtime?: string;
  image?: string;
  namespace?: string;
  workload_kind?: string;
  service_aliases?: string[];
  secret_refs?: number;
  config_map_refs?: number;
  env_vars?: string[];
  runtime_needs?: RuntimeNeeds;
  inferred_owners?: string[];
}

export interface InfraDiscoveryEdge {
  consumer: string;
  producer: string;
  source?: string;
  operation?: string;
  operation_key?: string;
  reason?: string;
  evidence?: string;
}

export interface InfraDiscoveryResponse {
  source: string;
  imported: boolean;
  nodes: InfraDiscoveryNode[];
  edges: InfraDiscoveryEdge[];
  warnings?: string[];
  report?: SyncReport;
}

export interface DiscoveredSpecInfo {
  interface_id?: string;
  operation_keys?: string[];
  service_name: string;
  interface_name: string;
  rel_path: string;
  protocol: Protocol;
}

export interface InferredDepInfo {
  consumer: string;
  producer: string;
  operation_key?: string;
  used_fields?: string[];
  source: string;
  evidence?: string;
}

export interface ClientSnapshot {
  consumer: string;
  producer: string;
  rel_path: string;
  producer_path: string;
  matched_operations?: number;
  used_missing_operations?: string[];
  missing_operations?: string[];
  extra_operations?: string[];
}

export interface RouteMatch {
  service_name: string;
  route: string;
  operation: string;
  location: string;
  spec_path: string;
}

export interface ImplementationFinding {
  code: string;
  service_name: string;
  operation?: string;
  spec_path?: string;
  location?: string;
  message: string;
}

export interface DiscoverScanResult {
  client_snapshots?: ClientSnapshot[];
  route_matches?: RouteMatch[];
  implementation_findings?: ImplementationFinding[];
  path: string;
  imported: boolean;
  services: DiscoveredService[];
  specs: DiscoveredSpecInfo[];
  dependencies: InferredDepInfo[];
  codeowners?: Record<string, string>;
  report?: SyncReport;
}

export interface SimulateTraceResult {
  spans_processed: number;
  services_discovered: number;
  edges_recorded: number;
  operations_recorded: number;
}

export interface AuditEvent {
  id: string;
  entity_type: string;
  entity_id: string;
  action: string;
  actor: string;
  actor_type: string;
  payload?: Record<string, unknown>;
  occurred_at: string;
}

export interface APIKey {
  id: string;
  key_prefix: string;
  name: string;
  team_id: string;
  scopes: string[];
  agent_name?: string;
  agent_framework?: string;
  created_at: string;
  expires_at?: string;
  last_used_at?: string;
  revoked_at?: string;
}

export interface WebhookConfig {
  id: string;
  team_id?: string;
  kind: "webhook" | "slack";
  url: string;
  secret?: string;
  events: string[];
  enabled: boolean;
  created_at: string;
  updated_at?: string;
}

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
