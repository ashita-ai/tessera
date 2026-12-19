import type { GoResponseKey, ResponseRead } from "../impact";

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

