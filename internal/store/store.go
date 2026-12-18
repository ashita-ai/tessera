package store

import (
	"context"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
)

// ServiceFilter controls service listing queries.
type ServiceFilter struct {
	TeamID      string
	Environment string
	Query       string
	Limit       int
	Offset      int
}

// ChangeSetFilter controls changeset listing queries.
type ChangeSetFilter struct {
	Query         string
	ServiceID     string
	ParticipantID string // producer or affected consumer
	Status        domain.ChangeSetStatus
	Limit         int
	Offset        int
}

// PendingSummary is a queue entry. It deliberately excludes all proposal
// documents. Load the current review before acting on the entry.
type PendingSummary struct {
	Consumer    *PendingConsumer  `json:"consumer,omitempty"`
	ID          string            `json:"changeset_id"`
	ServiceID   string            `json:"service_id"`
	Producer    string            `json:"producer"`
	Environment string            `json:"environment"`
	Title       string            `json:"title"`
	ChangeType  domain.ChangeType `json:"change_type"`
	Commit      string            `json:"commit_sha,omitempty"`
	CreatedAt   time.Time         `json:"created_at"`
}

// PendingConsumer records this consumer's original assignment and most
// recent response. Only a new assessment can confirm the work is current.
type PendingConsumer struct {
	ServiceID string             `json:"service_id"`
	Required  bool               `json:"required_at_proposal"`
	Response  domain.AckResponse `json:"response,omitempty"`
}

type PendingFilter struct {
	ServiceID       string
	ConsumerID      string
	IncludeConsumer bool
	AfterID         string
	Limit           int
}

// AuditFilter controls audit log listing queries.
type AuditFilter struct {
	EntityType string
	EntityID   string
	Action     string
	Limit      int
	Offset     int
}

// ReleaseRecord stores the exact serialized bytes alongside their digest.
// Receipt and audit event share an ID and are committed together.
type ReleaseRecord struct {
	ID          string
	ChangeSetID string
	Phase       string
	SHA256      string
	Document    string
}

type ReleaseLookup struct {
	ID          string
	ContractID  string
	ChangeSetID string
	Phase       string
}

// RolloutRecord belongs to an existing publication. An empty ConsumerID
// starts a new review, superseding all earlier responses for that publication.
type RolloutRecord struct {
	ID, PublicationID, ConsumerID, SHA256, Document string
}

// DiscoverySnapshot contains only inferred evidence. Declarations and measured
// traffic have independent lifetimes and are never retired on a rescan.
type DiscoverySnapshot struct {
	Origin        string          // stable scan identifier, never a raw repository URL or local path
	Namespaces    map[string]bool // nil refreshes the entire origin
	Bindings      map[domain.KubernetesResource]string
	Dependencies  []domain.ServiceDependency
	Endpoints     []domain.ServiceEndpoint
	OutboundCalls []domain.OutboundCall
}

// StaticDependencyKey identifies a static consumer->producer operation edge.
type StaticDependencyKey struct {
	ConsumerServiceID string
	ProducerServiceID string
	OperationKey      string
}

// GraphSummary describes a service without loading contract or review bodies.
type GraphSummary struct {
	Protocols              []domain.Protocol
	ServiceAliases         []string
	Interfaces, Operations int
	Calls, Errors          int64
	Pending                bool
}

// ActiveContractSummary is the routing and drift data for one published interface.
type ActiveContractSummary struct {
	ServiceID, InterfaceID, ContractID string
	Protocol                           domain.Protocol
	PublishedAt                        time.Time
	Guarantees                         *domain.ServiceGuarantees
	OperationKeys                      []string
}

const KubernetesOrigin = "kubernetes"

// Store is the persistence contract implemented by both SQLite and PostgreSQL backends.
type Store interface {
	Close() error
	Ping(ctx context.Context) error
	Dialect() string
	Stats(ctx context.Context) (Stats, error)
	GraphSummaries(ctx context.Context, environment string) (map[string]GraphSummary, error)

	// Teams
	CreateTeam(ctx context.Context, t *domain.Team) error
	GetTeam(ctx context.Context, id string) (*domain.Team, error)
	GetTeamBySlug(ctx context.Context, slug string) (*domain.Team, error)
	ListTeams(ctx context.Context) ([]domain.Team, error)
	UpdateTeam(ctx context.Context, t *domain.Team) error

	// Services
	CreateService(ctx context.Context, s *domain.Service) error
	GetService(ctx context.Context, id string) (*domain.Service, error)
	GetServiceByName(ctx context.Context, name, env string) (*domain.Service, error)
	GetServiceByOTelName(ctx context.Context, otelName string) (*domain.Service, error)
	GetKubernetesBinding(ctx context.Context, resource domain.KubernetesResource) (*domain.KubernetesBinding, error)
	ReplaceDiscovery(ctx context.Context, snapshot DiscoverySnapshot) error
	ListServiceEndpoints(ctx context.Context) ([]domain.ServiceEndpoint, error)
	ListOutboundCalls(ctx context.Context) ([]domain.OutboundCall, error)
	ListDiscoveryOrigins(ctx context.Context, prefix string) ([]string, error)
	ListDirectStaticDependencyKeys(ctx context.Context) (map[StaticDependencyKey]bool, error)
	ListServices(ctx context.Context, f ServiceFilter) ([]domain.Service, error)
	UpdateService(ctx context.Context, s *domain.Service) error
	DeleteService(ctx context.Context, id string) error

	// Service Interfaces
	CreateInterface(ctx context.Context, iface *domain.ServiceInterface) error
	GetInterface(ctx context.Context, id string) (*domain.ServiceInterface, error)
	GetInterfaceByName(ctx context.Context, serviceID, name string) (*domain.ServiceInterface, error)
	ListInterfacesByService(ctx context.Context, serviceID string) ([]domain.ServiceInterface, error)
	UpdateInterface(ctx context.Context, iface *domain.ServiceInterface) error

	// Contracts
	CreateContract(ctx context.Context, c *domain.Contract) error
	GetContract(ctx context.Context, id string) (*domain.Contract, error)
	GetContractByVersion(ctx context.Context, interfaceID, version string) (*domain.Contract, error)
	GetActiveContract(ctx context.Context, interfaceID string) (*domain.Contract, error)
	ActiveContractSummaries(ctx context.Context, serviceIDs []string) (map[string][]ActiveContractSummary, error)
	ListContractsByInterface(ctx context.Context, interfaceID string) ([]domain.Contract, error)
	DeprecateActiveContracts(ctx context.Context, interfaceID string) error

	// Service Dependencies (Topology Edges)
	UpsertDependency(ctx context.Context, dep *domain.ServiceDependency) error
	SetReleaseCondition(ctx context.Context, id string, expected time.Time, condition *domain.ReleaseCondition) (*domain.ServiceDependency, error)
	SaveDeclaration(ctx context.Context, dep *domain.ServiceDependency, expected time.Time) error
	GetDependency(ctx context.Context, id string) (*domain.ServiceDependency, error)
	ListDependencies(ctx context.Context, consumerID, producerID string) ([]domain.ServiceDependency, error)
	ListAllDependencies(ctx context.Context) ([]domain.ServiceDependency, error)
	DeleteDependency(ctx context.Context, id string) error

	// Observed Operations (OTLP Server Spans)
	RecordObservedOperation(ctx context.Context, op *domain.ObservedOperation) error
	ListObservedOperations(ctx context.Context, serviceID string) ([]domain.ObservedOperation, error)
	ListAllObservedOperations(ctx context.Context) ([]domain.ObservedOperation, error)

	// WithSnapshot keeps related reads on the same database revision.
	// The callback must only read and use the supplied store.
	WithSnapshot(ctx context.Context, fn func(Store) error) error

	// WithServiceTx serializes contract transitions for one producer. Use only
	// the supplied store inside fn. Returning an error rolls back all writes.
	WithServiceTx(ctx context.Context, serviceID string, fn func(Store) error) error

	// Atomic ChangeSets & Acknowledgments
	CreateChangeSet(ctx context.Context, cs *domain.ChangeSet) error
	GetChangeSet(ctx context.Context, id string) (*domain.ChangeSet, error)
	ListChangeSets(ctx context.Context, f ChangeSetFilter) ([]domain.ChangeSet, error)
	ListPendingSummaries(ctx context.Context, f PendingFilter) ([]PendingSummary, error)
	UpdateChangeSet(ctx context.Context, cs *domain.ChangeSet) error
	UpsertAcknowledgment(ctx context.Context, ack *domain.Acknowledgment) error
	ListAcknowledgments(ctx context.Context, changeSetID string) ([]domain.Acknowledgment, error)

	// Audit Log (append-only)
	AppendAuditEvent(ctx context.Context, ev *domain.AuditEvent) error
	ListAuditEvents(ctx context.Context, f AuditFilter) ([]domain.AuditEvent, error)
	AppendRelease(ctx context.Context, record ReleaseRecord, contractIDs []string) error
	GetRelease(ctx context.Context, lookup ReleaseLookup) (*ReleaseRecord, error)
	AppendRollout(ctx context.Context, record RolloutRecord) error
	RolloutRecords(ctx context.Context, publicationID, throughEvent string) ([]RolloutRecord, error)

	// API Keys
	CreateAPIKey(ctx context.Context, k *domain.APIKey) error
	GetAPIKeyByHash(ctx context.Context, keyHash string) (*domain.APIKey, error)
	ListAPIKeys(ctx context.Context, teamID string) ([]domain.APIKey, error)
	RevokeAPIKey(ctx context.Context, id string) error
	TouchAPIKey(ctx context.Context, id string, at time.Time) error

	// Webhooks / Slack configs
	CreateWebhook(ctx context.Context, w *domain.WebhookConfig) error
	ListWebhooks(ctx context.Context, teamID string) ([]domain.WebhookConfig, error)
	DeleteWebhook(ctx context.Context, id string) error

	// Repositories
	CreateRepo(ctx context.Context, r *domain.Repo) error
	GetRepo(ctx context.Context, id string) (*domain.Repo, error)
	ListRepos(ctx context.Context) ([]domain.Repo, error)
	UpdateRepo(ctx context.Context, r *domain.Repo) error
	DeleteRepo(ctx context.Context, id string) error
}

// Stats contains counts for the topology overview.
type Stats struct {
	Teams             int   `json:"teams"`
	Services          int   `json:"services"`
	Interfaces        int   `json:"interfaces"`
	Contracts         int   `json:"contracts"`
	ActiveContracts   int   `json:"active_contracts"`
	Repos             int   `json:"repos"`
	PendingChangeSets int   `json:"pending_changesets"`
	ObservedCalls     int64 `json:"observed_calls"`
	Dependencies      int   `json:"dependencies"`
}
