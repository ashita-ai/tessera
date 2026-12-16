package discovery

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func kubePreview(t *testing.T, input, ns string) *domain.InfraDiscoveryResponse {
	t.Helper()
	got, err := ParseKubernetesManifests([]byte(input), ns)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func kubeNodesByName(t *testing.T, result *domain.InfraDiscoveryResponse) map[string]domain.InfraNode {
	t.Helper()
	nodes := map[string]domain.InfraNode{}
	for _, n := range result.Nodes {
		if _, exists := nodes[n.Name]; exists {
			t.Fatalf("duplicate map identity %q", n.Name)
		}
		nodes[n.Name] = n
	}
	for _, e := range result.Edges {
		if e.Consumer == e.Producer || nodes[e.Consumer].Name == "" || nodes[e.Producer].Name == "" {
			t.Fatalf("invalid edge %+v", e)
		}
	}
	return nodes
}

func TestKubernetesListParity(t *testing.T) {
	// Include a second Service selecting the same pod and repeat that pod
	// name in a different namespace. Names should be stable across orderings.
	raw := []byte(`{"kind":"List","items":[
		{"kind":"Service","metadata":{"namespace":"blue","name":"cache"},"spec":{"selector":{"app":"db","slot":"active"}}},
		{"kind":"Service","metadata":{"namespace":"blue","name":"cache-alias"},"spec":{"selector":{"app":"db","slot":"active"}}},
		{"kind":"StatefulSet","metadata":{"namespace":"green","name":"data"},"spec":{"template":{"metadata":{"labels":{"app":"db","slot":"active"}}}}},
		{"kind":"StatefulSet","metadata":{"namespace":"blue","name":"data","labels":{"team":"ops"}},"spec":{"template":{"metadata":{"labels":{"app":"db","slot":"active","owner":"ops"}},"spec":{"containers":[{"image":"redis:7"}]}}}},
		{"kind":"StatefulSet","metadata":{"namespace":"blue","name":"standby","labels":{"app":"db","slot":"active"}},"spec":{"template":{"metadata":{"labels":{"app":"db","slot":"standby"}}}}},
		{"kind":"DaemonSet","metadata":{"namespace":"green","name":"agent"},"spec":{"template":{"spec":{"containers":[{"env":[
			{"name":"Z_ADDR","value":"cache.blue:6379"},
			{"name":"A_URL","value":"redis://user:private-marker@cache-alias.blue.svc.cluster.local.:6379/a?secret=private-marker"},
			{"name":"BAD_ADDR","value":"cache:6379"},
			{"name":"BAD_URL","value":"https://cache.blue.example.org"},
			{"name":"SELF_URL","value":"https://agent"}
		]}]}}}}
	]}`)
	live, err := ParseKubernetesListJSON(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if offline := kubePreview(t, string(raw), ""); !reflect.DeepEqual(live, offline) {
		t.Fatalf("offline %+v differs from live %+v", offline, live)
	}
	nodes := kubeNodesByName(t, live)
	db := nodes["data.blue"]
	if len(nodes) != 4 || db.WorkloadKind != "StatefulSet" || db.Kind != domain.NodeDatabase ||
		!slices.Equal(db.ServiceAliases, []string{"cache", "cache-alias"}) || !slices.Equal(db.InferredOwners, []string{"ops"}) {
		t.Fatalf("expected one canonical data node in each namespace, got %+v", nodes)
	}
	if len(live.Edges) != 1 || live.Edges[0].Consumer != "agent" || live.Edges[0].Producer != db.Name ||
		live.Edges[0].Evidence != "env:A_URL" || live.Edges[0].OperationKey != "*" || live.Edges[0].Source != "kubernetes:env" {
		t.Fatalf("expected only one cross-namespace edge with stable evidence, got %+v", live.Edges)
	}
	assertKubePrivacy(t, live)
	scoped, err := ParseKubernetesListJSON(raw, " green ")
	if err != nil || len(scoped.Nodes) != 2 || len(scoped.Edges) != 0 {
		t.Fatalf("unexpected scoped result %+v, err %v", scoped, err)
	}
}

func assertKubePrivacy(t *testing.T, result *domain.InfraDiscoveryResponse) {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private-marker") {
		t.Fatal("raw configuration data escaped into the graph")
	}
}

func TestKubernetesRenderedChart(t *testing.T) {
	result := kubePreview(t, `---
kind: Secret
metadata: {name: private-marker}
stringData: {value: "http://private-marker"}
---
kind: ConfigMap
metadata: {name: private-marker}
data: {url: "http://cache:80"}
---
kind: Deployment
metadata:
  name: app
  annotations: {internal: private-marker}
spec:
  template:
    spec:
      containers:
      - image: example/app:1
        envFrom:
        - secretRef: {name: private-marker}
        - configMapRef: {name: private-marker}
        env:
        - name: API_KEY
          valueFrom: {secretKeyRef: {key: private-marker, name: private-marker}}
        - name: CACHE_HOST
          valueFrom: {configMapKeyRef: {name: private-marker, key: private-marker}}
        - {name: PASSWORD, value: "cache:80"}
      initContainers:
      - envFrom:
        - secretRef: {name: private-marker}
        env:
        - {name: INIT_ADDR, value: "dns:///db:5432"}
---
kind: ServiceList
items:
- metadata: {name: db}
- metadata: {name: cache}
- metadata: {name: outside, namespace: green}
`, "blue")
	nodes := kubeNodesByName(t, result)
	app := nodes["app"]
	if len(nodes) != 3 || app.Namespace != "blue" || app.SecretRefs != 3 || app.ConfigMapRefs != 2 {
		t.Fatalf("unexpected scoped chart nodes %+v", nodes)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "3 Secret and 2 ConfigMap") {
		t.Fatalf("missing reference warning %v", result.Warnings)
	}
	if len(result.Edges) != 1 || result.Edges[0].Producer != "db" || result.Edges[0].Evidence != "env:INIT_ADDR" {
		t.Fatalf("unexpected calls %+v", result.Edges)
	}
	assertKubePrivacy(t, result)
}

func TestKubernetesTypedListWithoutItemKinds(t *testing.T) {
	const raw = `{"kind":"ServiceList","items":[{"metadata":{"name":"cache"}}]}`
	live, err := ParseKubernetesListJSON([]byte(raw), "blue")
	if err != nil {
		t.Fatal(err)
	}
	offline := kubePreview(t, raw, "blue")
	if !reflect.DeepEqual(live, offline) || len(live.Nodes) != 1 || live.Nodes[0].Namespace != "blue" || live.Nodes[0].WorkloadKind != "Service" {
		t.Fatalf("unexpected typed list results, live %+v, offline %+v", live, offline)
	}
}

func TestKubernetesAmbiguousAndSelectorlessServices(t *testing.T) {
	result := kubePreview(t, `
kind: List
items:
- kind: Deployment
  metadata: {name: api}
  spec: {template: {metadata: {labels: {app: web}}}}
- kind: Deployment
  metadata: {name: canary}
  spec: {template: {metadata: {labels: {app: web}}}}
- kind: Service
  metadata: {name: api}
  spec: {selector: {app: web}}
- kind: Deployment
  metadata: {name: upstream}
- kind: Service
  metadata: {name: upstream}
- kind: Deployment
  metadata: {name: client}
  spec:
    template:
      spec:
        containers:
        - env:
          - {name: API_HOST, value: api}
          - {name: UPSTREAM_HOST, value: upstream}
`, "")
	nodes := kubeNodesByName(t, result)
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "default/api") {
		t.Errorf("missing ambiguous alias warning %v", result.Warnings)
	}
	if len(nodes) != 6 || len(result.Edges) != 2 {
		t.Fatalf("expected distinct Service targets: %+v", result)
	}
	for _, edge := range result.Edges {
		if nodes[edge.Producer].WorkloadKind != "Service" {
			t.Fatalf("ambiguous and selectorless calls must stay on the Service: %+v", edge)
		}
	}
}

func TestKubernetesNamesCannotCollide(t *testing.T) {
	docs := []string{
		"kind: Deployment\nmetadata: {name: cart, namespace: blue}",
		"kind: Deployment\nmetadata: {name: cart, namespace: green}",
		"kind: Deployment\nmetadata: {name: cart.blue, namespace: default}",
		"kind: Deployment\nmetadata: {name: stripe-api, namespace: blue}",
		`kind: Deployment
metadata: {name: client, namespace: blue}
spec:
  template:
    spec:
      containers:
      - env:
        - {name: OPENAI_BASE_URL, value: "http://cart:8080"}
        - {name: PAYMENT_URL, value: "https://api.stripe.com/v1"}
`,
	}
	result := kubePreview(t, strings.Join(docs, "\n---\n"), "")
	slices.Reverse(docs)
	if !reflect.DeepEqual(result, kubePreview(t, strings.Join(docs, "\n---\n"), "")) {
		t.Fatal("map identities depend on manifest order")
	}
	nodes := kubeNodesByName(t, result)
	if len(nodes) != 6 || len(result.Edges) != 2 || nodes[result.Edges[0].Producer].Namespace != "blue" || nodes[result.Edges[1].Producer].Kind != domain.NodeExternal {
		t.Fatalf("expected distinct qualified, literal and external names: %+v", result)
	}
	if !slices.Equal(nodes["client"].RuntimeNeeds.ExternalAPIs, []string{"stripe-api"}) || result.Edges[1].Evidence != "env:PAYMENT_URL" {
		t.Fatalf("explicit local URL must override provider key hints: %+v", result)
	}
}

func TestKubernetesSystemNamespaceOptIn(t *testing.T) {
	const manifests = `
kind: List
items:
- kind: Deployment
  metadata: {name: dns, namespace: kube-system}
- kind: Service
  metadata: {name: kubernetes, namespace: default}
`
	if all := kubePreview(t, manifests, ""); len(all.Nodes) != 0 || len(all.Warnings) != 1 {
		t.Fatalf("expected empty preview with guidance: %+v", all)
	}
	if scoped := kubePreview(t, manifests, "kube-system"); len(scoped.Nodes) != 1 || scoped.Nodes[0].Name != "dns" {
		t.Fatalf("explicit namespace ignored: %+v", scoped)
	}
}

func TestKubernetesInvalidInput(t *testing.T) {
	for _, raw := range []string{
		"kind: Secret\nstringData: [private-marker",
		"kind: Deployment\nmetadata: {name: [private-marker]}",
		"kind: Deployment\nmetadata: {name: app}\n---\nkind: Deployment\nmetadata: {name: app, namespace: default}",
	} {
		if _, err := ParseKubernetesManifests([]byte(raw), ""); err == nil || strings.Contains(err.Error(), "private-marker") {
			t.Fatalf("expected safe validation error, got %v", err)
		}
	}
	for _, raw := range []string{`{}`, `{"items":[{"kind":"Deployment"}]}`, `{"items":[{"kind":"Deployment","metadata":{"name":"app"},"spec":{"template":{"spec":{"containers":[{"env":[{"name":"PASSWORD","value":12345678}]}]}}}}]}`} {
		if _, err := ParseKubernetesListJSON([]byte(raw), ""); err == nil || strings.Contains(err.Error(), "12345678") {
			t.Fatalf("expected safe list validation error, got %v", err)
		}
	}
}

func TestKubernetesDestination(t *testing.T) {
	for _, tc := range []struct {
		key, raw string
		want     kubeID
	}{
		{"CACHE_HOST", "cache", kubeID{"blue", "cache"}},
		{"PGHOST", "db", kubeID{"blue", "db"}},
		{"api_endpoint", "api.other", kubeID{"other", "api"}},
		{"GRPC_ADDR", "dns:///API.other.svc:8000", kubeID{"other", "api"}},
		{"APP_URL", "http://app.other.svc.cluster.local.:80/path", kubeID{"other", "app"}},
		{"APP_URL", "https://app.other.example.com", kubeID{}},
		{"APP_URL", "https://app.other.svc.example.com", kubeID{}},
		{"APP_URL", "https://api..svc", kubeID{}},
		{"DB_HOST", "[::1]:4000", kubeID{}},
		{"PASSWORD", "db:4000", kubeID{}},
		{"COLOR", "cache", kubeID{}},
		{"OTEL_EXPORTER_OTLP_ENDPOINT", "telemetry-receiver:4317", kubeID{"blue", "telemetry-receiver"}},
		{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://telemetry-receiver.obs.svc.cluster.local:4317", kubeID{"obs", "telemetry-receiver"}},
		{"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "https://telemetry-receiver.obs.svc:4318/v1/metrics", kubeID{"obs", "telemetry-receiver"}},
		{"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "telemetry-receiver.obs.svc.cluster.local:4317", kubeID{"obs", "telemetry-receiver"}},
		{"OTEL_EXPORTER_OTLP_ENDPOINT", "https://otlp.external.example.com:4317", kubeID{}},
	} {
		if got, ok := kubeDestination(tc.raw, tc.key, "blue"); got != tc.want || ok != (tc.want.name != "") {
			t.Errorf("%q %q resolved to %+v, %v, want %+v", tc.key, tc.raw, got, ok, tc.want)
		}
	}
}

func TestKubernetesOTLPEndpointResolutionEnvAndConfigMap(t *testing.T) {
	manifests := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: telemetry-receiver
  namespace: obs
spec:
  template:
    metadata:
      labels: { app: telemetry-receiver }
    spec:
      containers:
      - name: receiver
        image: acme/telemetry-receiver:1.0
---
apiVersion: v1
kind: Service
metadata:
  name: telemetry-receiver
  namespace: obs
spec:
  selector: { app: telemetry-receiver }
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: otel-shared-cfg
  namespace: app
data:
  OTEL_EXPORTER_OTLP_ENDPOINT: "http://telemetry-receiver.obs.svc.cluster.local:4317"
  OTEL_EXPORTER_OTLP_LOGS_ENDPOINT: "telemetry-receiver.obs.svc.cluster.local:4318/v1/logs"
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: direct-svc
  namespace: obs
spec:
  template:
    spec:
      containers:
      - name: app
        image: acme/direct-svc:1.0
        env:
        - name: OTEL_EXPORTER_OTLP_TRACES_ENDPOINT
          value: "telemetry-receiver:4317"
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: envfrom-svc
  namespace: app
spec:
  template:
    spec:
      containers:
      - name: app
        image: acme/envfrom-svc:1.0
        envFrom:
        - configMapRef:
            name: otel-shared-cfg
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: keyref-svc
  namespace: app
spec:
  template:
    spec:
      containers:
      - name: app
        image: acme/keyref-svc:1.0
        env:
        - name: OTEL_EXPORTER_OTLP_METRICS_ENDPOINT
          valueFrom:
            configMapKeyRef:
              name: otel-shared-cfg
              key: OTEL_EXPORTER_OTLP_LOGS_ENDPOINT
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: external-only-svc
  namespace: app
spec:
  template:
    spec:
      containers:
      - name: app
        image: acme/external-only-svc:1.0
        env:
        - name: OTEL_EXPORTER_OTLP_ENDPOINT
          value: "https://ingest.vendor.example.com:4317"
`

	// 1. ParseKubernetesManifests (cluster/file discovery)
	parsed, err := ParseKubernetesManifests([]byte(manifests), "")
	if err != nil {
		t.Fatalf("ParseKubernetesManifests: %v", err)
	}
	rawJSON, _ := json.Marshal(parsed)
	if strings.Contains(string(rawJSON), "otel-shared-cfg") {
		t.Fatalf("ConfigMap name leaked into output: %s", rawJSON)
	}
	hasEdge := func(edges []domain.InferredDepInfo, consumer, producer string) bool {
		for _, e := range edges {
			if e.Consumer == consumer && e.Producer == producer {
				return true
			}
		}
		return false
	}
	for _, consumer := range []string{"direct-svc", "envfrom-svc", "keyref-svc"} {
		if !hasEdge(parsed.Edges, consumer, "telemetry-receiver") {
			t.Fatalf("ParseKubernetesManifests missing OTLP edge %s -> telemetry-receiver in %+v", consumer, parsed.Edges)
		}
	}
	if hasEdge(parsed.Edges, "external-only-svc", "telemetry-receiver") {
		t.Fatalf("external OTLP endpoint must not resolve to internal service: %+v", parsed.Edges)
	}

	// 2. AutoDetect (repo scan)
	root := t.TempDir()
	k8sDir := filepath.Join(root, "k8s")
	if err := os.MkdirAll(k8sDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k8sDir, "telemetry.yaml"), []byte(manifests), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := AutoDetect(root, nil)
	if err != nil {
		t.Fatalf("AutoDetect: %v", err)
	}
	for _, consumer := range []string{"direct-svc", "envfrom-svc", "keyref-svc"} {
		if !hasEdge(res.Dependencies, consumer, "telemetry-receiver") {
			t.Fatalf("AutoDetect missing OTLP edge %s -> telemetry-receiver in %+v", consumer, res.Dependencies)
		}
	}
	if hasEdge(res.Dependencies, "external-only-svc", "telemetry-receiver") {
		t.Fatalf("AutoDetect external OTLP endpoint must not resolve to internal service: %+v", res.Dependencies)
	}
}

func BenchmarkKubernetesSelectors(b *testing.B) {
	// One broad shared label and one selective label per Service.
	var items []kubeObject
	for i := range 5000 {
		name := fmt.Sprintf("worker-%d", i)
		var pod, svc kubeObject
		pod.Kind, pod.Metadata.Name = "Deployment", name
		pod.Spec.Template.Metadata.Labels = map[string]string{"tier": "app", "id": name}
		svc.Kind, svc.Metadata.Name = "Service", name+"-svc"
		svc.Spec.Selector = map[string]any{"tier": "app", "id": name}
		items = append(items, svc, pod)
	}
	b.ReportAllocs()
	for b.Loop() {
		result, err := kubeGraph(items, "")
		if err != nil || len(result.Nodes) != len(items)/2 {
			b.Fatalf("selector resolution failed: %v", err)
		}
	}
}
