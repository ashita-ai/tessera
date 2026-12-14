package discovery

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func roundTripKubeSnapshot(t *testing.T, local *domain.InfraDiscoveryResponse) *domain.InfraDiscoveryResponse {
	t.Helper()
	raw, err := json.Marshal(NewKubernetesSnapshot(local))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private-marker") || strings.Contains(string(raw), "service_names\":null") {
		t.Fatalf("unsafe or incomplete snapshot: %s", raw)
	}
	var upload KubernetesSnapshot
	if err := json.Unmarshal(raw, &upload); err != nil {
		t.Fatal(err)
	}
	got, err := upload.Map()
	if err != nil {
		t.Fatal(err)
	}
	if got.Namespace != local.Namespace || got.Source != "kubernetes" || got.AllNamespaces || got.Nodes == nil || got.Edges == nil {
		t.Fatalf("wrong refresh scope: %+v", got)
	}
	return got
}

func TestKubernetesSnapshotRedactionAndIdentity(t *testing.T) {
	local := kubePreview(t, `kind: List
items:
- kind: Deployment
  metadata: {name: stripe-api}
- kind: Service
  metadata: {name: stripe-api}
- kind: StatefulSet
  metadata: {name: queue}
  spec: {template: {spec: {containers: [{image: rabbitmq}]}}}
- kind: DaemonSet
  metadata: {name: worker, labels: {team: private-marker}}
  spec:
    template:
      spec:
        containers:
        - image: private-marker
          envFrom:
          - secretRef: {name: private-marker}
          - configMapRef: {name: private-marker}
          env:
          - {name: private-marker, value: "https://api.stripe.com/private-marker"}
          - {name: QUEUE_HOST, value: queue}
          - {name: PAYMENTS_HOST, value: stripe-api}
`, "test")
	local.Warnings = append(local.Warnings, "private-marker")
	for i := range local.Edges {
		local.Edges[i].OperationKey = "private-marker"
		local.Edges[i].Source = "private-marker"
	}
	got := roundTripKubeSnapshot(t, local)
	nodes := kubeNodesByName(t, got)
	if len(nodes) != 5 || len(got.Edges) != 3 || len(got.Warnings) != 0 || nodes["worker"].ConfigMapRefs != 1 || nodes["worker"].SecretRefs != 1 {
		t.Fatalf("unexpected map: %+v", got)
	}
	for _, orig := range local.Nodes {
		n := nodes[orig.Name]
		if n.RuntimeNeeds != nil || n.Image != "" || len(n.InferredOwners) != 0 || n.Kind != orig.Kind || kubeIdentity(n) != kubeIdentity(orig) || !slices.Equal(n.Tags, orig.Tags) {
			t.Fatalf("unexpected node: %+v", n)
		}
	}
	for _, e := range got.Edges {
		if e.Evidence != "" || e.OperationKey != "*" || e.Source != "kubernetes:env" {
			t.Fatalf("unexpected edge: %+v", e)
		}
	}
}

func TestKubernetesSnapshotSelectorAndEmptyRefresh(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const rollout = `kind: List
items:
- kind: Deployment
  metadata: {name: api}
  spec: {template: {metadata: {labels: {release: blue}}}}
- kind: Deployment
  metadata: {name: api-next}
  spec: {template: {metadata: {labels: {release: green}}}}
- kind: Deployment
  metadata: {name: web}
  spec: {template: {spec: {containers: [{env: [{name: API_HOST, value: api}]}]}}}
- kind: Service
  metadata: {name: api}
  spec: {selector: {release: COLOR}}
`
	importMap := func(got *domain.InfraDiscoveryResponse) {
		t.Helper()
		report, err := ImportInfrastructure(ctx, st, got)
		if err != nil || len(report.Errors) != 0 || report.DependenciesInferred != len(got.Edges) {
			t.Fatalf("import: %+v, %v", report, err)
		}
	}
	key := domain.KubernetesResource{Namespace: "shop", Kind: "Service", Name: "api"}
	for _, tc := range []struct{ color, target string }{{"blue", "api"}, {"green", "api-next"}, {"green", "api-next"}} {
		got := roundTripKubeSnapshot(t, kubePreview(t, strings.Replace(rollout, "COLOR", tc.color, 1), "shop"))
		workload := kubeNodesByName(t, got)[tc.target]
		if !slices.Equal(workload.ServiceNames, []string{"api"}) || slices.Contains(workload.ServiceAliases, "api") != (tc.target != "api") {
			t.Fatalf("incorrect bindings for %s: %+v", tc.color, workload)
		}
		importMap(got)
		target, err := st.GetServiceByName(ctx, tc.target, "production")
		if err != nil {
			t.Fatal(err)
		}
		binding, err := st.GetKubernetesBinding(ctx, key)
		if err != nil || binding.ID != target.ID {
			t.Fatalf("wrong binding for %s: %+v, %v", tc.color, binding, err)
		}
		deps, err := st.ListAllDependencies(ctx)
		if err != nil || len(deps) != 1 || deps[0].ProducerServiceID != target.ID || deps[0].OperationKey != "*" {
			t.Fatalf("wrong dependencies for %s: %+v, %v", tc.color, deps, err)
		}
	}
	importMap(roundTripKubeSnapshot(t, kubePreview(t, strings.Replace(rollout, "COLOR", "blue", 1), "other")))
	importMap(roundTripKubeSnapshot(t, kubePreview(t, "kind: List\nitems: []", "shop")))
	if _, err := st.GetKubernetesBinding(ctx, key); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected obsolete binding to be removed: %v", err)
	}
	key.Namespace = "other"
	other, err := st.GetKubernetesBinding(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	deps, err := st.ListAllDependencies(ctx)
	if err != nil || len(deps) != 1 || deps[0].ProducerServiceID != other.ID {
		t.Fatalf("empty refresh crossed namespaces: %+v, %v", deps, err)
	}
}

func TestKubernetesSnapshotValidation(t *testing.T) {
	local := kubePreview(t, `kind: List
items:
- kind: Deployment
  metadata: {name: api}
- kind: Service
  metadata: {name: db}
`, "shop")
	for name, mutate := range map[string]func(*KubernetesSnapshot){
		"no namespace":          func(s *KubernetesSnapshot) { s.Namespace = "" },
		"invalid namespace":     func(s *KubernetesSnapshot) { s.Namespace = "shop.prod" },
		"long namespace":        func(s *KubernetesSnapshot) { s.Namespace = strings.Repeat("n", 64) },
		"missing nodes":         func(s *KubernetesSnapshot) { s.Nodes = nil },
		"missing edges":         func(s *KubernetesSnapshot) { s.Edges = nil },
		"missing Service names": func(s *KubernetesSnapshot) { s.Nodes[0].ServiceNames = nil },
		"duplicate node":        func(s *KubernetesSnapshot) { s.Nodes[1].Name = "api" },
		"duplicate resource":    func(s *KubernetesSnapshot) { s.Nodes[1].WorkloadKind, s.Nodes[1].ResourceName = "Deployment", "api" },
		"duplicate alias":       func(s *KubernetesSnapshot) { s.Nodes[0].ServiceNames = []string{"public", "public"} },
		"duplicate Service":     func(s *KubernetesSnapshot) { s.Nodes[0].ServiceNames = []string{"db"} },
		"invalid alias":         func(s *KubernetesSnapshot) { s.Nodes[0].ServiceNames = []string{"db.other"} },
		"invalid resource":      func(s *KubernetesSnapshot) { s.Nodes[0].ResourceName = "a..z" },
		"forged display name":   func(s *KubernetesSnapshot) { s.Nodes[0].Name = "other" },
		"invalid kind":          func(s *KubernetesSnapshot) { s.Nodes[0].Kind = "unknown" },
		"invalid workload":      func(s *KubernetesSnapshot) { s.Nodes[0].WorkloadKind = "Secret" },
		"external workload":     func(s *KubernetesSnapshot) { s.Nodes[1].Kind = domain.NodeExternal },
		"unknown provider": func(s *KubernetesSnapshot) {
			s.Nodes[1] = KubernetesSnapshotNode{Name: "db", Kind: domain.NodeExternal, ServiceNames: []string{}}
		},
		"negative references":  func(s *KubernetesSnapshot) { s.Nodes[0].SecretRefs = -1 },
		"excessive references": func(s *KubernetesSnapshot) { s.Nodes[0].ConfigMapRefs = 1 << 30 },
		"missing consumer":     func(s *KubernetesSnapshot) { s.Edges[0].Consumer = "unknown" },
		"missing producer":     func(s *KubernetesSnapshot) { s.Edges[0].Producer = "unknown" },
		"self dependency":      func(s *KubernetesSnapshot) { s.Edges[0].Producer = "api" },
		"duplicate dependency": func(s *KubernetesSnapshot) { s.Edges = append(s.Edges, s.Edges[0]) },
		"Service as caller":    func(s *KubernetesSnapshot) { s.Edges[0] = KubernetesSnapshotEdge{"db", "api"} },
	} {
		t.Run(name, func(t *testing.T) {
			s := NewKubernetesSnapshot(local)
			s.Edges = []KubernetesSnapshotEdge{{"api", "db"}}
			mutate(&s)
			if got, err := s.Map(); !errors.Is(err, domain.ErrInvalidInput) || got != nil {
				t.Fatalf("expected invalid input, got %+v, %v", got, err)
			}
		})
	}
}
