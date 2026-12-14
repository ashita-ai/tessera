package discovery

import (
	"regexp"
	"slices"
	"strconv"

	"github.com/ashita-ai/tessera/internal/domain"
)

// KubernetesSnapshot is the data needed to refresh one namespace on a
// remote server. Keep this allowlist independent of the local preview.
type KubernetesSnapshot struct {
	Namespace string                   `json:"namespace"`
	Nodes     []KubernetesSnapshotNode `json:"nodes"`
	Edges     []KubernetesSnapshotEdge `json:"edges"`
}

type KubernetesSnapshotNode struct {
	Name          string          `json:"name"`
	ResourceName  string          `json:"resource_name"`
	WorkloadKind  string          `json:"workload_kind"`
	Kind          domain.NodeKind `json:"kind"`
	ServiceNames  []string        `json:"service_names"`
	SecretRefs    int             `json:"secret_refs"`
	ConfigMapRefs int             `json:"config_map_refs"`
}

type KubernetesSnapshotEdge struct {
	Consumer string `json:"consumer"`
	Producer string `json:"producer"`
}

// NewKubernetesSnapshot projects a complete, single-namespace discovery.
// A missing result must never turn into an authoritative empty refresh.
func NewKubernetesSnapshot(res *domain.InfraDiscoveryResponse) KubernetesSnapshot {
	if res == nil || res.Source != "kubernetes" || res.AllNamespaces || res.Nodes == nil || res.Edges == nil {
		return KubernetesSnapshot{}
	}
	s := KubernetesSnapshot{
		Namespace: res.Namespace,
		Nodes:     make([]KubernetesSnapshotNode, 0, len(res.Nodes)),
		Edges:     make([]KubernetesSnapshotEdge, 0, len(res.Edges)),
	}
	for _, n := range res.Nodes {
		if n.Kind != domain.NodeExternal && n.Namespace != res.Namespace {
			return KubernetesSnapshot{}
		}
		s.Nodes = append(s.Nodes, KubernetesSnapshotNode{
			Name: n.Name, ResourceName: n.ResourceName, WorkloadKind: n.WorkloadKind, Kind: n.Kind,
			ServiceNames: append([]string{}, n.ServiceNames...), SecretRefs: n.SecretRefs, ConfigMapRefs: n.ConfigMapRefs,
		})
	}
	for _, e := range res.Edges {
		s.Edges = append(s.Edges, KubernetesSnapshotEdge{Consumer: e.Consumer, Producer: e.Producer})
	}
	return s
}

var snapshotLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
var snapshotSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// IsValidKubernetesNamespace checks that the upload scope is one DNS label.
func IsValidKubernetesNamespace(name string) bool {
	return len(name) <= 63 && snapshotLabel.MatchString(name)
}

// Map validates the complete snapshot before it can replace existing evidence.
func (s KubernetesSnapshot) Map() (*domain.InfraDiscoveryResponse, error) {
	if !IsValidKubernetesNamespace(s.Namespace) {
		return nil, domain.InvalidInput("expected a single Kubernetes namespace")
	}
	if s.Nodes == nil || s.Edges == nil {
		return nil, domain.InvalidInput("Kubernetes snapshot requires explicit nodes and edges arrays")
	}

	nodes := make(map[string]KubernetesSnapshotNode, len(s.Nodes))
	services := map[string]bool{}
	registerService := func(name string) bool {
		if len(name) > 63 || !snapshotLabel.MatchString(name) || services[name] || (s.Namespace == "default" && name == "kubernetes") {
			return false
		}
		services[name] = true
		return true
	}
	var objects []kubeObject
	external := map[string]bool{}
	for _, n := range s.Nodes {
		if n.Name == "" || nodes[n.Name].Name != "" || !n.Kind.Valid() || n.ServiceNames == nil {
			return nil, domain.InvalidInput("each Kubernetes node requires a unique name, a valid kind and a service_names array")
		}
		nodes[n.Name] = n
		if n.SecretRefs < 0 || n.ConfigMapRefs < 0 || n.SecretRefs > 1<<20 || n.ConfigMapRefs > 1<<20 {
			return nil, domain.InvalidInput("invalid Kubernetes reference counts")
		}
		if n.Kind == domain.NodeExternal || n.WorkloadKind == "Service" {
			if len(n.ServiceNames) != 0 || n.SecretRefs != 0 || n.ConfigMapRefs != 0 {
				return nil, domain.InvalidInput("only workloads can have Kubernetes Service aliases or configuration references")
			}
		}
		if n.Kind == domain.NodeExternal {
			if n.WorkloadKind != "" || n.ResourceName != "" {
				return nil, domain.InvalidInput("external providers cannot have a Kubernetes resource identity")
			}
			external[n.Name] = true
			continue
		}
		if !kubeKind(n.WorkloadKind) || len(n.ResourceName) > 253 || !snapshotSubdomain.MatchString(n.ResourceName) {
			return nil, domain.InvalidInput("invalid Kubernetes workload kind or resource name")
		}
		if n.WorkloadKind == "Service" && (n.Kind != domain.NodeService || !registerService(n.ResourceName)) {
			return nil, domain.InvalidInput("invalid or duplicate Kubernetes Service")
		}
		for _, name := range n.ServiceNames {
			if !registerService(name) {
				return nil, domain.InvalidInput("invalid or duplicate Kubernetes Service binding")
			}
		}
		objects = append(objects, kubeObject{Kind: n.WorkloadKind, Metadata: kubeMetadata{Name: n.ResourceName, Namespace: s.Namespace}})
	}

	// Reuse discovery's deterministic name disambiguation and tags. Only
	// standalone Services appear as objects; selected ones travel as bindings.
	res, err := kubeGraph(objects, s.Namespace)
	if err != nil {
		return nil, domain.InvalidInput("duplicate Kubernetes resource")
	}
	reserved := map[string]bool{}
	for i := range res.Nodes {
		node := &res.Nodes[i]
		n := nodes[node.Name]
		if n.WorkloadKind != node.WorkloadKind || n.ResourceName != node.ResourceName {
			return nil, domain.InvalidInput("Kubernetes node name does not match its resource identity")
		}
		reserved[node.Name], reserved[node.ResourceName] = true, true
		node.RuntimeNeeds = nil
		node.Kind = n.Kind
		if n.Kind != domain.NodeService {
			node.Tags = append(node.Tags, string(n.Kind))
		}
		node.SecretRefs, node.ConfigMapRefs = n.SecretRefs, n.ConfigMapRefs
		node.ServiceNames = slices.Clone(n.ServiceNames)
		slices.Sort(node.ServiceNames)
		for _, name := range node.ServiceNames {
			if name != node.ResourceName {
				node.ServiceAliases = append(node.ServiceAliases, name)
			}
		}
	}

	// External targets are only the scanner's known providers. A local
	// workload can already own that name, in which case discovery adds a suffix.
	for _, provider := range externalPatterns {
		name := provider.name
		for i := 2; reserved[name]; i++ {
			name = provider.name + "." + strconv.Itoa(i)
		}
		if external[name] {
			res.Nodes = append(res.Nodes, domain.InfraNode{Name: name, Kind: domain.NodeExternal, Runtime: "kubernetes", Tags: []string{"live-infra", "kubernetes", "external"}})
		}
	}
	if len(res.Nodes) != len(s.Nodes) {
		return nil, domain.InvalidInput("unknown Kubernetes external provider")
	}

	seen := map[KubernetesSnapshotEdge]bool{}
	for _, e := range s.Edges {
		c := nodes[e.Consumer]
		if c.Kind != domain.NodeService || c.WorkloadKind == "Service" || nodes[e.Producer].Name == "" || e.Consumer == e.Producer || seen[e] {
			return nil, domain.InvalidInput("invalid or duplicate Kubernetes dependency")
		}
		seen[e] = true
		delete(external, e.Producer)
		res.Edges = append(res.Edges, domain.InferredDepInfo{
			Consumer: e.Consumer, Producer: e.Producer, OperationKey: "*", Source: "kubernetes:env",
		})
	}
	if len(external) != 0 {
		return nil, domain.InvalidInput("external providers require a Kubernetes dependency")
	}
	sortInfraGraph(res)
	return res, nil
}
