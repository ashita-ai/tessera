package domain

import "time"

// Repo represents a registered Git repository or local directory tracked by Tessera
// for continuous contract, service, and static dependency auto-discovery.
type Repo struct {
	ID                  string      `json:"id"`
	Name                string      `json:"name"`
	GitURL              string      `json:"git_url"`
	DefaultBranch       string      `json:"default_branch"`
	OwnerTeamID         string      `json:"owner_team_id"`
	OwnerTeamName       string      `json:"owner_team_name,omitempty"`
	SpecPaths           []string    `json:"spec_paths,omitempty"`
	SyncEnabled         bool        `json:"sync_enabled"`
	PollIntervalSeconds int         `json:"poll_interval_seconds"`
	LastSyncedAt        *time.Time  `json:"last_synced_at,omitempty"`
	LastSyncedCommit    string      `json:"last_synced_commit,omitempty"`
	LastSyncError       string      `json:"last_sync_error,omitempty"`
	LastSyncSummary     *SyncReport `json:"last_sync_summary,omitempty"`
	CreatedAt           time.Time   `json:"created_at"`
	UpdatedAt           time.Time   `json:"updated_at"`
	DeletedAt           *time.Time  `json:"deleted_at,omitempty"`
}

// SyncReport summarizes the result of syncing a repository or importing a scanned directory.
type SyncReport struct {
	RepoID               string    `json:"repo_id,omitempty"`
	RepoName             string    `json:"repo_name,omitempty"`
	CommitSHA            string    `json:"commit_sha,omitempty"`
	ServicesDiscovered   []string  `json:"services_discovered"`
	SpecsFound           int       `json:"specs_found"`
	ContractsPublished   int       `json:"contracts_published"`
	ChangeSetsCreated    int       `json:"changesets_created"`
	DependenciesInferred int       `json:"dependencies_inferred"`
	CodeOwnersFound      int       `json:"codeowners_found"`
	Errors               []string  `json:"errors,omitempty"`
	SyncedAt             time.Time `json:"synced_at"`
}

// DiscoveredService describes a service or infrastructure node automatically detected in a repository or directory.
type DiscoveredService struct {
	ServiceAliases []string      `json:"service_aliases,omitempty"`
	Name           string        `json:"name"`
	Kind           NodeKind      `json:"kind,omitempty"`
	Language       string        `json:"language,omitempty"`
	RootPath       string        `json:"root_path,omitempty"`
	Source         string        `json:"source"`
	Stub           bool          `json:"stub,omitempty"`
	Interfaces     []string      `json:"interfaces,omitempty"`
	Dependencies   []string      `json:"dependencies,omitempty"`
	RuntimeNeeds   *RuntimeNeeds `json:"runtime_needs,omitempty"`
}

// DiscoveredSpecInfo describes an API specification file assigned to a discovered service.
type DiscoveredSpecInfo struct {
	// Local explore snapshots link only unambiguous, imported interfaces.
	InterfaceID   string   `json:"interface_id,omitempty"`
	OperationKeys []string `json:"operation_keys,omitempty"`
	ServiceName   string   `json:"service_name"`
	InterfaceName string   `json:"interface_name"`
	RelPath       string   `json:"rel_path"`
	Protocol      Protocol `json:"protocol"`
}

// InferredDepInfo describes a static service-to-service dependency edge inferred from repository files.
type InferredDepInfo struct {
	Consumer     string   `json:"consumer"`
	Producer     string   `json:"producer"`
	OperationKey string   `json:"operation_key,omitempty"`
	UsedFields   []string `json:"used_fields,omitempty"`
	Source       string   `json:"source"`
	Evidence     string   `json:"evidence,omitempty"`
}

// ClientSnapshot links a bundled client spec to the service that owns it.
// The operation lists describe the differences from the producer's document.
type ClientSnapshot struct {
	MatchedOperations     int      `json:"matched_operations,omitempty"`
	Consumer              string   `json:"consumer"`
	Producer              string   `json:"producer"`
	RelPath               string   `json:"rel_path"`
	ProducerPath          string   `json:"producer_path"`
	UsedMissingOperations []string `json:"used_missing_operations,omitempty"`
	MissingOperations     []string `json:"missing_operations,omitempty"`
	ExtraOperations       []string `json:"extra_operations,omitempty"`
}

// RouteMatch links one source registration to an unambiguous OpenAPI
// operation. It describes the method and path only, not the handler's behavior.
type RouteMatch struct {
	ServiceName string `json:"service_name"`
	Route       string `json:"route"`
	Location    string `json:"location"`
	Operation   string `json:"operation"`
	SpecPath    string `json:"spec_path"`
}

// ImplementationFinding describes a static comparison of source and contract.
// A scan is advisory and never changes the results of an observed traffic check.
type ImplementationFinding struct {
	Code        string `json:"code"`
	ServiceName string `json:"service_name"`
	Operation   string `json:"operation,omitempty"`
	SpecPath    string `json:"spec_path,omitempty"`
	Location    string `json:"location,omitempty"`
	Message     string `json:"message"`
}

// ScanResponse is returned by local directory auto-discovery scans.
type ScanResponse struct {
	RouteMatches           []RouteMatch            `json:"route_matches,omitempty"`
	ClientSnapshots        []ClientSnapshot        `json:"client_snapshots,omitempty"`
	ImplementationFindings []ImplementationFinding `json:"implementation_findings,omitempty"`
	Path                   string                  `json:"path"`
	Imported               bool                    `json:"imported"`
	Services               []DiscoveredService     `json:"services"`
	Specs                  []DiscoveredSpecInfo    `json:"specs"`
	Dependencies           []InferredDepInfo       `json:"dependencies"`
	CodeOwners             map[string]string       `json:"codeowners,omitempty"`
	Report                 *SyncReport             `json:"report,omitempty"`
}

// KubernetesResourceKey stores the namespaced workload identity on an imported service.
const KubernetesResourceKey = "tessera.kubernetes.resource"

// KubernetesResource identifies a workload or Service in a single cluster.
type KubernetesResource struct {
	Namespace, Kind, Name string
}

// KubernetesBinding is the resolved target needed by a trace receiver.
type KubernetesBinding struct {
	ID   string
	Kind NodeKind
}

// InfraNode describes a live workload, database, queue, or external dependency discovered from Docker or Kubernetes.
type InfraNode struct {
	ResourceName   string   `json:"resource_name,omitempty"` // Original workload name, before namespace disambiguation.
	WorkloadKind   string   `json:"workload_kind,omitempty"`
	ServiceAliases []string `json:"service_aliases,omitempty"`
	// ServiceNames includes the matching Service even if it has the same
	// name as its workload. A workload name alone does not imply a DNS entry.
	ServiceNames   []string      `json:"-"`
	SecretRefs     int           `json:"secret_refs,omitempty"`
	ConfigMapRefs  int           `json:"config_map_refs,omitempty"`
	Name           string        `json:"name"`
	Kind           NodeKind      `json:"kind"`
	Image          string        `json:"image,omitempty"`
	Namespace      string        `json:"namespace,omitempty"`
	Runtime        string        `json:"runtime,omitempty"`
	InferredOwners []string      `json:"inferred_owners,omitempty"`
	RuntimeNeeds   *RuntimeNeeds `json:"runtime_needs,omitempty"`
	Tags           []string      `json:"tags,omitempty"`
}

// InfraDiscoveryResponse is returned by live Docker and Kubernetes discovery endpoints.
type InfraDiscoveryResponse struct {
	// Only a live all-namespaces list is authoritative for omitted namespaces.
	AllNamespaces bool `json:"-"`
	// Namespace identifies the scope to refresh even if no workloads remain.
	Namespace string            `json:"-"`
	Source    string            `json:"source"`
	Imported  bool              `json:"imported"`
	Nodes     []InfraNode       `json:"nodes"`
	Edges     []InferredDepInfo `json:"edges"`
	Warnings  []string          `json:"warnings,omitempty"`
	Report    *SyncReport       `json:"report,omitempty"`
}
