package domain

import "time"

// Protocol identifies the native interface protocol of a service contract.
type Protocol string

const (
	ProtocolOpenAPI    Protocol = "openapi"
	ProtocolGRPC       Protocol = "grpc"
	ProtocolGraphQL    Protocol = "graphql"
	ProtocolAsyncAPI   Protocol = "asyncapi"
	ProtocolJSONSchema Protocol = "json_schema"
)

// Valid reports whether p is a known protocol.
func (p Protocol) Valid() bool {
	switch p {
	case ProtocolOpenAPI, ProtocolGRPC, ProtocolGraphQL, ProtocolAsyncAPI, ProtocolJSONSchema:
		return true
	default:
		return false
	}
}

// CompatibilityMode controls which schema/API changes are treated as breaking.
type CompatibilityMode string

const (
	CompatBackward CompatibilityMode = "backward"
	CompatForward  CompatibilityMode = "forward"
	CompatFull     CompatibilityMode = "full"
	CompatNone     CompatibilityMode = "none"
)

// Valid reports whether a compatibility comparison mode is supported.
func (mode CompatibilityMode) Valid() bool {
	switch mode {
	case CompatBackward, CompatForward, CompatFull, CompatNone:
		return true
	}
	return false
}

// SemverMode controls version number assignment when publishing contracts.
type SemverMode string

const (
	SemverAuto    SemverMode = "auto"
	SemverSuggest SemverMode = "suggest"
	SemverEnforce SemverMode = "enforce"
)

// ContractStatus tracks the lifecycle of an immutable published contract version.
type ContractStatus string

const (
	ContractActive     ContractStatus = "active"
	ContractDeprecated ContractStatus = "deprecated"
	ContractRetired    ContractStatus = "retired"
)

// ChangeType classifies semantic version impact.
type ChangeType string

const (
	ChangePatch ChangeType = "patch"
	ChangeMinor ChangeType = "minor"
	ChangeMajor ChangeType = "major"
)

// ChangeSeverity classifies individual diff items.
type ChangeSeverity string

const (
	SeverityBreaking ChangeSeverity = "breaking"
	SeverityWarning  ChangeSeverity = "warning"
	SeverityInfo     ChangeSeverity = "info"
)

// DependencySource identifies how a service-to-service edge was discovered.
type DependencySource string

const (
	SourceDeclared DependencySource = "declared"
	SourceOTLP     DependencySource = "otlp"
	SourceStatic   DependencySource = "static"
)

// DependencyStatus tracks verification state of a service edge.
type DependencyStatus string

const (
	DepActive     DependencyStatus = "active"
	DepUnverified DependencyStatus = "unverified"
	DepStale      DependencyStatus = "stale"
	DepRejected   DependencyStatus = "rejected"
)

// ChangeSetStatus tracks the lifecycle of an atomic breaking-change proposal.
type ChangeSetStatus string

const (
	ChangeSetPending   ChangeSetStatus = "pending"
	ChangeSetApproved  ChangeSetStatus = "approved"
	ChangeSetPublished ChangeSetStatus = "published"
	ChangeSetRejected  ChangeSetStatus = "rejected"
	ChangeSetWithdrawn ChangeSetStatus = "withdrawn"
	ChangeSetExpired   ChangeSetStatus = "expired"
)

// AckResponse is a consumer service's response to a breaking ChangeSet.
type AckResponse string

const (
	AckApproved AckResponse = "approved"
	// AckReady satisfies the consumer's review while reserving publication
	// for a separate producer decision. Older servers reject this value.
	AckReady     AckResponse = "ready"
	AckMigrating AckResponse = "migrating"
	AckBlocked   AckResponse = "blocked"
)

// Consents applies to ChangeSets. Rollout decisions have their own protocol.
func (r AckResponse) Consents() bool {
	return r == AckApproved || r == AckReady
}

// ServiceTier indicates operational criticality.
type ServiceTier string

const (
	TierCritical ServiceTier = "critical"
	TierStandard ServiceTier = "standard"
	TierInternal ServiceTier = "internal"
)

// NodeKind classifies a node in the service & infrastructure topology.
type NodeKind string

const (
	NodeService  NodeKind = "service"
	NodeDatabase NodeKind = "database"
	NodeQueue    NodeKind = "queue"
	NodeExternal NodeKind = "external"
)

// Valid reports whether k is a known node kind.
func (k NodeKind) Valid() bool {
	switch k {
	case NodeService, NodeDatabase, NodeQueue, NodeExternal:
		return true
	default:
		return false
	}
}

// RuntimeNeeds captures what a service exposes, depends on at runtime, and who maintains it.
type RuntimeNeeds struct {
	EnvVars        []string          `json:"env_vars,omitempty"`
	Databases      []string          `json:"databases,omitempty"`
	Queues         []string          `json:"queues,omitempty"`
	ExternalAPIs   []string          `json:"external_apis,omitempty"`
	InferredOwners []string          `json:"inferred_owners,omitempty"`
	ExposedRoutes  []string          `json:"exposed_routes,omitempty"`
	RouteLocations map[string]string `json:"route_locations,omitempty"` // Source operation to repository-relative file:line.
}

// Team owns one or more services and receives coordination notifications.
type Team struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Slug            string         `json:"slug"`
	SlackChannel    string         `json:"slack_channel,omitempty"`
	SlackWebhookURL string         `json:"-"`
	Metadata        map[string]any `json:"metadata,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DeletedAt       *time.Time     `json:"deleted_at,omitempty"`
}

// Service is a first-class deployable unit or infrastructure node in the topology.
type Service struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	DisplayName     string         `json:"display_name,omitempty"`
	Description     string         `json:"description,omitempty"`
	Environment     string         `json:"environment"`
	OwnerTeamID     string         `json:"owner_team_id"`
	OwnerTeamName   string         `json:"owner_team_name,omitempty"`
	Kind            NodeKind       `json:"kind"`
	Language        string         `json:"language,omitempty"`
	RuntimeNeeds    *RuntimeNeeds  `json:"runtime_needs,omitempty"`
	RepoURL         string         `json:"repo_url,omitempty"`
	RepoPath        string         `json:"repo_path,omitempty"`
	OTelServiceName string         `json:"otel_service_name"`
	Tier            ServiceTier    `json:"tier"`
	Tags            []string       `json:"tags,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DeletedAt       *time.Time     `json:"deleted_at,omitempty"`
}

// ServiceInterface is a protocol-typed API surface exposed by a Service
// (e.g. an OpenAPI HTTP API, a gRPC proto package, a GraphQL schema).
type ServiceInterface struct {
	ID                string            `json:"id"`
	ServiceID         string            `json:"service_id"`
	Name              string            `json:"name"`
	Protocol          Protocol          `json:"protocol"`
	Description       string            `json:"description,omitempty"`
	CompatibilityMode CompatibilityMode `json:"compatibility_mode"`
	SemverMode        SemverMode        `json:"semver_mode"`
	BasePath          string            `json:"base_path,omitempty"`
	ActiveContractID  string            `json:"active_contract_id,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`
	UpdatedAt         time.Time         `json:"updated_at"`
	DeletedAt         *time.Time        `json:"deleted_at,omitempty"`
}

// ServiceGuarantees captures operational/behavioral SLA & SLO expectations on a service interface.
type ServiceGuarantees struct {
	LatencyP99Ms     *float64       `json:"latency_p99_ms,omitempty" yaml:"latency_p99_ms,omitempty"`
	LatencyP95Ms     *float64       `json:"latency_p95_ms,omitempty" yaml:"latency_p95_ms,omitempty"`
	AvailabilityPct  *float64       `json:"availability_pct,omitempty" yaml:"availability_pct,omitempty"`
	RateLimitRPS     *int           `json:"rate_limit_rps,omitempty" yaml:"rate_limit_rps,omitempty"`
	AuthScheme       string         `json:"auth_scheme,omitempty" yaml:"auth_scheme,omitempty"`
	Idempotent       *bool          `json:"idempotent,omitempty" yaml:"idempotent,omitempty"`
	DeprecationDays  *int           `json:"deprecation_days,omitempty" yaml:"deprecation_days,omitempty"`
	MaxErrorRatePct  *float64       `json:"max_error_rate_pct,omitempty" yaml:"max_error_rate_pct,omitempty"`
	CustomGuarantees map[string]any `json:"custom,omitempty" yaml:"custom,omitempty"`
}

// Operation is a single callable unit extracted from a contract spec:
//   - OpenAPI: "GET /users/{id}"
//   - gRPC:    "orders.v1.OrderService/CreateOrder"
//   - GraphQL: "Query.user" / "Mutation.createOrder"
type Operation struct {
	Key            string   `json:"key"`
	Method         string   `json:"method"`
	Path           string   `json:"path"`
	Summary        string   `json:"summary,omitempty"`
	Deprecated     bool     `json:"deprecated,omitempty"`
	RequestFields  []string `json:"request_fields,omitempty"`
	ResponseFields []string `json:"response_fields,omitempty"`
	StatusCodes    []string `json:"status_codes,omitempty"`
	AuthRequired   bool     `json:"auth_required,omitempty"`
}

// Contract is an immutable published version of a ServiceInterface.
type Contract struct {
	ID              string             `json:"id"`
	InterfaceID     string             `json:"interface_id"`
	ServiceID       string             `json:"service_id"`
	Version         string             `json:"version"`
	Protocol        Protocol           `json:"protocol"`
	RawSpec         string             `json:"raw_spec"`
	SpecHash        string             `json:"spec_hash"`
	Operations      []Operation        `json:"operations"`
	Guarantees      *ServiceGuarantees `json:"guarantees,omitempty"`
	Status          ContractStatus     `json:"status"`
	PublishedByTeam string             `json:"published_by_team"`
	PublishedBy     string             `json:"published_by,omitempty"`
	CommitSHA       string             `json:"commit_sha,omitempty"`
	PublishedAt     time.Time          `json:"published_at"`
}

// DiffLocation preserves the exact path of a finding repeated across responses.
type DiffLocation struct {
	Operation string `json:"operation"`
	Path      string `json:"path"`
}

// DiffChange represents a single semantic or wire-level change between two contract specs.
type DiffChange struct {
	Locations []DiffLocation `json:"locations,omitempty"`
	// AffectedOperations lists known users of a shared schema type when
	// Operation alone cannot describe the impact. Empty means unknown.
	AffectedOperations []string       `json:"affected_operations,omitempty"`
	Code               string         `json:"code"`
	Operation          string         `json:"operation,omitempty"`
	Path               string         `json:"path"`
	Direction          string         `json:"direction,omitempty"` // "request", "response", "wire", "operation", "slo", "auth"
	Severity           ChangeSeverity `json:"severity"`
	Message            string         `json:"message"`
	Suggestion         string         `json:"suggestion,omitempty"`
	OldValue           string         `json:"old_value,omitempty"`
	NewValue           string         `json:"new_value,omitempty"`
	FieldPath          string         `json:"field_path,omitempty"`
	// ExcludedKeys records named properties outside a dictionary wildcard,
	// indexed by zero-based field segment. Preserve these in pending reviews.
	ExcludedKeys map[int][]string `json:"excluded_keys,omitempty"`
}

// DiffResult summarizes a protocol-native diff between two contract revisions.
type DiffResult struct {
	Protocol      Protocol     `json:"protocol"`
	IsBreaking    bool         `json:"is_breaking"`
	ChangeType    ChangeType   `json:"change_type"`
	Changes       []DiffChange `json:"changes"`
	BreakingCount int          `json:"breaking_count"`
	WarningCount  int          `json:"warning_count"`
	InfoCount     int          `json:"info_count"`
	Summary       string       `json:"summary"`
}

// ServiceEndpoint records a discovered host and optional base path served by a service.
type ServiceEndpoint struct {
	Origin    string `json:"origin"`
	ServiceID string `json:"service_id"`
	Host      string `json:"host"`
	BasePath  string `json:"base_path,omitempty"`
	Source    string `json:"source"` // "openapi", "tessera.yaml", "kubernetes", "alias"
}

// OutboundCall records an extracted outbound call signal from a consumer service
// so cross-repo relinking can resolve dependencies regardless of import order.
type OutboundCall struct {
	Origin            string `json:"origin"`
	ConsumerServiceID string `json:"consumer_service_id"`
	Protocol          string `json:"protocol"` // "http", "grpc", "host", "env"
	OperationKey      string `json:"operation_key,omitempty"`
	TargetHost        string `json:"target_host,omitempty"`
	TargetEnv         string `json:"target_env,omitempty"`
	CallSite          string `json:"call_site,omitempty"`
}

// ServiceDependency represents a directed consumer -> producer dependency edge,
// optionally scoped to a specific operation and set of fields.
type ServiceDependency struct {
	ReleaseCondition     *ReleaseCondition `json:"release_condition,omitempty"`
	ContractOperationKey string            `json:"contract_operation_key,omitempty"` // Matched operation for observed calls.
	ConsumerServiceName  string            `json:"consumer_service_name,omitempty"`  // Read-only labels for lists.
	ProducerServiceName  string            `json:"producer_service_name,omitempty"`
	DeclarationID        string            `json:"declaration_id,omitempty"` // Read-only coverage for observations.
	PromotionIssue       string            `json:"promotion_issue,omitempty"`
	InterfaceName        string            `json:"interface_name,omitempty"` // Read-only label for lists.
	CallSite             string            `json:"call_site,omitempty"`
	ID                   string            `json:"id"`
	ConsumerServiceID    string            `json:"consumer_service_id"`
	ProducerServiceID    string            `json:"producer_service_id"`
	InterfaceID          string            `json:"interface_id,omitempty"`
	OperationKey         string            `json:"operation_key"` // "*" for service-wide, or exact e.g. "GET /users/{id}"
	UsedFields           []string          `json:"used_fields,omitempty"`
	Source               DependencySource  `json:"source"`
	Status               DependencyStatus  `json:"status"`
	PinnedVersion        string            `json:"pinned_version,omitempty"`
	CallCount            int64             `json:"call_count"`
	ErrorCount           int64             `json:"error_count"`
	LatencyP50Ms         float64           `json:"latency_p50_ms"`
	LatencyP95Ms         float64           `json:"latency_p95_ms"`
	LatencyP99Ms         float64           `json:"latency_p99_ms"`
	Confidence           float64           `json:"confidence"`
	FirstSeenAt          time.Time         `json:"first_seen_at"`
	LastSeenAt           time.Time         `json:"last_seen_at"`
	CreatedAt            time.Time         `json:"created_at"`
	UpdatedAt            time.Time         `json:"updated_at"`
	// Subset of OTLP calls with a server operation and matching client parent.
	LinkedServerSpans int64 `json:"linked_server_spans,omitempty"`
	// Reported server end time of the newest attributed call. A peer hint
	// or an older row without a timestamp cannot establish recency.
	LastLinkedAt *time.Time `json:"last_linked_at,omitempty"`
}

// ClearUnobservedMetrics prepares a dependency for display. Older
// snapshots can store incidental counters alongside declarations and
// static call sites. Leave those records intact in storage.
func (d *ServiceDependency) ClearUnobservedMetrics() {
	if d.Source != SourceOTLP {
		d.CallCount, d.ErrorCount, d.LinkedServerSpans = 0, 0, 0
		d.LastLinkedAt = nil
		d.LatencyP50Ms, d.LatencyP95Ms, d.LatencyP99Ms = 0, 0, 0
	}
}

// ObservedOperation records real-time server-side traffic on a service operation
// ingested via OTLP traces. Used for Shadow API & Zombie Endpoint detection.
type ObservedOperation struct {
	ID           string    `json:"id"`
	ServiceID    string    `json:"service_id"`
	Protocol     Protocol  `json:"protocol"`
	OperationKey string    `json:"operation_key"`
	CallCount    int64     `json:"call_count"`
	ErrorCount   int64     `json:"error_count"`
	LatencyP50Ms float64   `json:"latency_p50_ms"`
	LatencyP95Ms float64   `json:"latency_p95_ms"`
	LatencyP99Ms float64   `json:"latency_p99_ms"`
	FirstSeenAt  time.Time `json:"first_seen_at"`
	LastSeenAt   time.Time `json:"last_seen_at"`
}

// InterfaceChange is one interface's proposed update inside an atomic ChangeSet.
type InterfaceChange struct {
	CompatibilityMode CompatibilityMode  `json:"compatibility_mode,omitempty"`
	InterfaceID       string             `json:"interface_id"`
	InterfaceName     string             `json:"interface_name"`
	Protocol          Protocol           `json:"protocol"`
	CurrentVersion    string             `json:"current_version,omitempty"`
	ProposedVersion   string             `json:"proposed_version"`
	RawSpec           string             `json:"raw_spec"`
	Guarantees        *ServiceGuarantees `json:"guarantees,omitempty"`
	Diff              DiffResult         `json:"diff"`
}

// MigrationStep describes one breaking change matched to a consumer.
type MigrationStep struct {
	// Distinguish unresolved observations without copying customer paths
	// into review records. A new dependency requires a new usage check.
	UnresolvedDependencyID string `json:"unresolved_dependency_id,omitempty"`
	NeedsUsageCheck        bool   `json:"needs_usage_check,omitempty"`
	CallSite               string `json:"call_site,omitempty"`
	InterfaceName          string `json:"interface_name"`
	Operation              string `json:"operation"`
	Code                   string `json:"code"`
	Path                   string `json:"path"`
	FieldPath              string `json:"field_path,omitempty"`
	Message                string `json:"message"`
	Action                 string `json:"action"`
}

// AffectedService identifies a downstream service impacted by a ChangeSet,
// enriched with live traffic data and ownership.
type AffectedService struct {
	Requirements       []ReviewRequirement `json:"requirements,omitempty"`
	MigrationSteps     []MigrationStep     `json:"migration_steps,omitempty"`
	ServiceID          string              `json:"service_id"`
	ServiceName        string              `json:"service_name"`
	OwnerTeamID        string              `json:"owner_team_id"`
	OwnerTeamName      string              `json:"owner_team_name"`
	AffectedOperations []string            `json:"affected_operations"`
	ObservedCalls      int64               `json:"observed_calls"`
	DependencySources  []string            `json:"dependency_sources"`
	Blocking           bool                `json:"blocking"`
	Reason             string              `json:"reason,omitempty"`
}

// ChangeSet is an atomic breaking-change proposal spanning one or more interfaces
// of a service (typically 1:1 with a PR or release commit).
type ChangeSet struct {
	CommitSHA        string            `json:"commit_sha,omitempty"`
	ID               string            `json:"id"`
	ServiceID        string            `json:"service_id"`
	ServiceName      string            `json:"service_name,omitempty"`
	Title            string            `json:"title"`
	Description      string            `json:"description,omitempty"`
	SourceRef        string            `json:"source_ref,omitempty"` // PR URL, branch, or commit SHA
	Status           ChangeSetStatus   `json:"status"`
	ChangeType       ChangeType        `json:"change_type"`
	ProposedByTeamID string            `json:"proposed_by_team_id"`
	ProposedByActor  string            `json:"proposed_by_actor,omitempty"`
	Changes          []InterfaceChange `json:"changes"`
	AffectedServices []AffectedService `json:"affected_services"`
	ForcePublished   bool              `json:"force_published,omitempty"`
	ForceReason      string            `json:"force_reason,omitempty"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
	ResolvedAt       *time.Time        `json:"resolved_at,omitempty"`
	ExpiresAt        *time.Time        `json:"expires_at,omitempty"`
}

// Acknowledgment records a downstream consumer service's sign-off on a ChangeSet.
type Acknowledgment struct {
	ID                string      `json:"id"`
	ChangeSetID       string      `json:"changeset_id"`
	ConsumerServiceID string      `json:"consumer_service_id"`
	ConsumerTeamID    string      `json:"consumer_team_id"`
	Response          AckResponse `json:"response"`
	Actor             string      `json:"actor,omitempty"`
	MigrationDeadline *time.Time  `json:"migration_deadline,omitempty"`
	Notes             string      `json:"notes,omitempty"`
	RespondedAt       time.Time   `json:"responded_at"`
}

// AuditEvent is an append-only record of every state transition in Tessera.
type AuditEvent struct {
	ID         string         `json:"id"`
	EntityType string         `json:"entity_type"`
	EntityID   string         `json:"entity_id"`
	Action     string         `json:"action"`
	Actor      string         `json:"actor"`
	ActorType  string         `json:"actor_type"` // "human", "agent", "api_key", "system"
	Payload    map[string]any `json:"payload,omitempty"`
	OccurredAt time.Time      `json:"occurred_at"`
}

// APIKey authenticates API clients, CI pipelines, and AI agents.
type APIKey struct {
	ID             string     `json:"id"`
	KeyHash        string     `json:"-"`
	KeyPrefix      string     `json:"key_prefix"`
	Name           string     `json:"name"`
	TeamID         string     `json:"team_id"`
	Scopes         []string   `json:"scopes"` // "read", "write", "admin"
	AgentName      string     `json:"agent_name,omitempty"`
	AgentFramework string     `json:"agent_framework,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
}

// WebhookConfig configures outbound event delivery (generic signed HTTP or Slack).
type WebhookConfig struct {
	ID        string    `json:"id"`
	TeamID    string    `json:"team_id,omitempty"` // empty = global
	Kind      string    `json:"kind"`              // "webhook" or "slack"
	URL       string    `json:"url"`
	Secret    string    `json:"-"`
	Events    []string  `json:"events"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DriftFindingKind classifies contract-vs-traffic discrepancies.
type DriftFindingKind string

const (
	DriftShadowOperation    DriftFindingKind = "shadow_operation"    // Observed in traffic, missing from contract
	DriftZombieOperation    DriftFindingKind = "zombie_operation"    // In contract, 0 traffic for zombie window
	DriftUndeclaredConsumer DriftFindingKind = "undeclared_consumer" // Observed caller not declared
	DriftStaleDependency    DriftFindingKind = "stale_dependency"    // Declared dependency with 0 recent traffic
	DriftSLOBreach          DriftFindingKind = "slo_breach"          // Observed latency/error rate violates contract SLO
)

// DriftFinding represents one contract-vs-reality mismatch.
type DriftFinding struct {
	InterfaceID       string           `json:"interface_id,omitempty"`
	InterfaceName     string           `json:"interface_name,omitempty"`
	PromotionIssue    string           `json:"promotion_issue,omitempty"`
	Kind              DriftFindingKind `json:"kind"`
	Severity          ChangeSeverity   `json:"severity"`
	ServiceID         string           `json:"service_id"`
	ServiceName       string           `json:"service_name"`
	ConsumerServiceID string           `json:"consumer_service_id,omitempty"`
	ConsumerName      string           `json:"consumer_name,omitempty"`
	OperationKey      string           `json:"operation_key,omitempty"`
	ObservedCalls     int64            `json:"observed_calls,omitempty"`
	ObservedP99Ms     float64          `json:"observed_p99_ms,omitempty"`
	ExpectedP99Ms     float64          `json:"expected_p99_ms,omitempty"`
	Message           string           `json:"message"`
}

// DriftReport aggregates all drift findings across a service or environment.
type DriftReport struct {
	GeneratedAt time.Time      `json:"generated_at"`
	ServiceID   string         `json:"service_id,omitempty"`
	Findings    []DriftFinding `json:"findings"`
	Counts      map[string]int `json:"counts"`
}
