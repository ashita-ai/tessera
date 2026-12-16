package discovery_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestInvalidExplicitOpenAPIFallsBackToInferredHTTP(t *testing.T) {
	const invalidSpec = `openapi: 3.0.3
info:
  title: Catalog API
  version: "1.0.0"
paths:
  /v1/books:
    get:
      responses:
        "200": { description: ok }
  /v1/books:
    get:
      responses:
        "200": { description: duplicate }
`
	const validSpec = `openapi: 3.0.3
info:
  title: Billing API
  version: "1.0.0"
paths:
  /v1/invoices:
    get:
      responses:
        "200": { description: ok }
`
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "services/catalog/openapi.yaml"), invalidSpec)
	mustWriteFile(t, filepath.Join(root, "services/catalog/routes.ts"), `
app.get("/v1/books", listBooks)
app.post("/v1/books", createBook)
`)
	mustWriteFile(t, filepath.Join(root, "services/billing/openapi.yaml"), validSpec)
	mustWriteFile(t, filepath.Join(root, "services/billing/routes.ts"), `app.get("/v1/invoices", listInvoices)`)

	detected, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var hasInvalidExplicit, hasInferredCatalog, hasInferredBilling bool
	for _, sp := range detected.Specs {
		if sp.ServiceName == "catalog" && sp.RelPath == "services/catalog/openapi.yaml" {
			hasInvalidExplicit = true
		}
		if sp.ServiceName == "catalog" && sp.InterfaceName == "inferred-http" {
			hasInferredCatalog = true
		}
		if sp.ServiceName == "billing" && sp.InterfaceName == "inferred-http" {
			hasInferredBilling = true
		}
	}
	if !hasInvalidExplicit || !hasInferredCatalog {
		t.Fatalf("expected both invalid explicit spec and inferred-http fallback for catalog: %+v", detected.Specs)
	}
	if hasInferredBilling {
		t.Fatalf("valid explicit spec service must not synthesize inferred-http: %+v", detected.Specs)
	}
	hasInvalidFinding := slices.ContainsFunc(detected.ImplementationFindings, func(f domain.ImplementationFinding) bool {
		return f.Code == "INVALID_OPENAPI" && f.ServiceName == "catalog"
	})
	if !hasInvalidFinding {
		t.Fatalf("expected INVALID_OPENAPI finding to remain visible: %+v", detected.ImplementationFindings)
	}

	st, _, syncer, team := setupDiscoveryTest(t)
	defer st.Close()
	scan, err := syncer.ScanAndImport(t.Context(), root, team.ID, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Report.Errors) == 0 {
		t.Fatalf("expected Report.Errors to still include invalid explicit OpenAPI parse error")
	}
	catSvc, err := st.GetServiceByName(t.Context(), "catalog", "production")
	if err != nil {
		t.Fatal(err)
	}
	ifaces, err := st.ListInterfacesByService(t.Context(), catSvc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ifaces) != 1 || ifaces[0].Name != "inferred-http" || ifaces[0].ActiveContractID == "" {
		t.Fatalf("expected catalog to have active inferred-http interface in store, got %+v", ifaces)
	}
	contract, err := st.GetContract(t.Context(), ifaces[0].ActiveContractID)
	if err != nil {
		t.Fatal(err)
	}
	var opKeys []string
	for _, op := range contract.Operations {
		opKeys = append(opKeys, op.Key)
	}
	slices.Sort(opKeys)
	if !slices.Equal(opKeys, []string{"GET /v1/books", "POST /v1/books"}) {
		t.Fatalf("unexpected inferred-http operations: %v", opKeys)
	}
}

func TestComposeDotEnvDockerfileRootAndDuplicateMerge(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, ".env"), `
CART_DIR=src/cart
TAG=2.0
DB_IMAGE=postgres:16-alpine
`)
	mustWriteFile(t, filepath.Join(root, "docker-compose.yml"), `
services:
  cart:
    build:
      context: .
      dockerfile: ${CART_DIR}/Dockerfile
    image: registry.example.org/cart:${TAG:-latest}
  backend:
    build:
      context: .
      dockerfile: backend/Dockerfile
  gateway:
    build: ./services/app
  db:
    image: ${DB_IMAGE}
`)
	mustWriteFile(t, filepath.Join(root, "src/cart/Dockerfile"), "FROM python:3.12\n")
	mustWriteFile(t, filepath.Join(root, "src/cart/main.py"), "from fastapi import FastAPI\napp = FastAPI()\n@app.get('/v1/cart')\ndef get_cart(): pass\n")
	mustWriteFile(t, filepath.Join(root, "backend/Dockerfile"), "FROM python:3.12\n")
	mustWriteFile(t, filepath.Join(root, "backend/pyproject.toml"), "[project]\nname = \"app\"\ndependencies = [\"uvicorn\"]\n")
	mustWriteFile(t, filepath.Join(root, "backend/main.py"), "from fastapi import FastAPI\napp = FastAPI()\n@app.get('/v1/health')\ndef health(): pass\n")
	mustWriteFile(t, filepath.Join(root, "services/app/package.json"), `{"name":"app","scripts":{"start":"node index.js"}}`)
	mustWriteFile(t, filepath.Join(root, "services/app/index.js"), `app.get('/v1/gateway', handler)`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]domain.DiscoveredService{}
	for _, s := range res.Services {
		byName[s.Name] = s
	}
	if _, dup := byName["app"]; dup {
		t.Fatalf("duplicate phantom service 'app' was not merged: %+v", res.Services)
	}
	if cart := byName["cart"]; cart.RootPath != "src/cart" || cart.Language != "python" {
		t.Fatalf("cart did not derive root from dockerfile + .env: %+v", cart)
	}
	if backend := byName["backend"]; backend.RootPath != "backend" || backend.Language != "python" {
		t.Fatalf("backend did not merge pyproject marker cleanly: %+v", backend)
	}
	if gw := byName["gateway"]; gw.RootPath != "services/app" || gw.Source != "docker-compose" {
		t.Fatalf("gateway did not merge directory service cleanly: %+v", gw)
	}
	if db := byName["db"]; db.Kind != domain.NodeDatabase {
		t.Fatalf("db image env substitution did not classify as database: %+v", db)
	}
	if res.RouteLocations["cart"]["GET /v1/cart"] == "" || res.RouteLocations["backend"]["GET /v1/health"] == "" || res.RouteLocations["gateway"]["GET /v1/gateway"] == "" {
		t.Fatalf("routes lost after compose root derivation/merge: %+v", res.RouteLocations)
	}
}

func TestCodeMarkersCSharpRustRubyPHPAndNoRootLanguageLeak(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "go.mod"), "module example.org/platform\n")
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"platform-root","private":true}`)
	mustWriteFile(t, filepath.Join(root, "services/billing/Billing.csproj"), `<Project Sdk="Microsoft.NET.Sdk.Web"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "services/engine/Cargo.toml"), "[package]\nname = \"engine\"\nversion = \"0.1.0\"\n")
	mustWriteFile(t, filepath.Join(root, "services/engine/src/main.rs"), "fn main() {}\n")
	mustWriteFile(t, filepath.Join(root, "services/shop/Gemfile"), "source 'https://rubygems.org'\ngem 'rails'\n")
	mustWriteFile(t, filepath.Join(root, "services/portal/composer.json"), `{"name":"acme/portal","require":{"laravel/framework":"^11.0"}}`)
	mustWriteFile(t, filepath.Join(root, "k8s/monitoring.yaml"), `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: grafana
  namespace: monitoring
spec:
  template:
    spec:
      containers:
      - name: grafana
        image: grafana/grafana:10.4.0
---
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: node-exporter
  namespace: monitoring
spec:
  template:
    spec:
      containers:
      - name: node-exporter
        image: quay.io/prometheus/node-exporter:v1.8.0
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]domain.DiscoveredService{}
	for _, s := range res.Services {
		byName[s.Name] = s
	}
	wantLang := map[string]string{
		"billing":       "csharp",
		"engine":        "rust",
		"shop":          "ruby",
		"portal":        "php",
		"grafana":       "",
		"node-exporter": "",
	}
	for name, lang := range wantLang {
		svc, ok := byName[name]
		if !ok {
			t.Fatalf("missing service %q in %+v", name, res.Services)
		}
		if svc.Language != lang {
			t.Fatalf("service %q language = %q, want %q", name, svc.Language, lang)
		}
	}
	if byName["node-exporter"].Kind != domain.NodeExternal {
		t.Fatalf("expected node-exporter to be NodeExternal, got %+v", byName["node-exporter"])
	}
}

func TestKubernetesNonMappingPatchArgsConfigMapAndExtensions(t *testing.T) {
	manifests := `
- op: replace
  path: /spec/replicas
  value: 3
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: scheduler-cfg
  namespace: prod
data:
  app.cfg: |
    # comment
    execution_api_server_url = http://api-svc:8080/v1/exec
    statsd_host = metrics-collector
    db_password = top-secret-value
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: prometheus-k8s
  namespace: monitoring
spec:
  template:
    metadata:
      labels: { app: prometheus }
    spec:
      containers:
      - name: prometheus
        image: prom/prometheus:v2.50.0
---
apiVersion: v1
kind: Service
metadata:
  name: prometheus-k8s
  namespace: monitoring
spec:
  selector: { app: prometheus }
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: api
  namespace: prod
spec:
  template:
    metadata:
      labels: { app: api }
    spec:
      containers:
      - name: api
        image: acme/api:1.0
---
apiVersion: v1
kind: Service
metadata:
  name: api-svc
  namespace: prod
spec:
  selector: { app: api }
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: metrics-collector
  namespace: prod
spec:
  template:
    metadata:
      labels: { app: metrics-collector }
    spec:
      containers:
      - name: collector
        image: otel/opentelemetry-collector:0.99.0
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ext-auth
  namespace: prod
spec:
  template:
    metadata:
      labels: { app: ext-auth }
    spec:
      containers:
      - name: auth
        image: acme/ext-auth:1.0
---
apiVersion: v1
kind: Service
metadata:
  name: ext-auth-svc
  namespace: prod
spec:
  selector: { app: ext-auth }
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: scheduler
  namespace: prod
spec:
  template:
    spec:
      containers:
      - name: scheduler
        image: acme/scheduler:1.0
        args:
        - --prometheus-url=http://prometheus-k8s.monitoring.svc:9090/
      volumes:
      - name: cfg
        configMap:
          name: scheduler-cfg
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: api-route
  namespace: prod
spec:
  hostnames:
  - api.example.org
  rules:
  - matches:
    - path:
        type: PathPrefix
        value: /v1
    backendRefs:
    - name: api-svc
      port: 8080
---
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata:
  name: api-auth-policy
  namespace: prod
spec:
  targetRefs:
  - group: gateway.networking.k8s.io
    kind: HTTPRoute
    name: api-route
  extAuth:
    http:
      backendRefs:
      - name: ext-auth-svc
        port: 9000
---
apiVersion: admissionregistration.k8s.io/v1
kind: MutatingWebhookConfiguration
metadata:
  name: api-mutator
webhooks:
- name: mutate.example.org
  clientConfig:
    service:
      name: api-svc
      namespace: prod
      path: /mutate-v1-pod
---
apiVersion: apiregistration.k8s.io/v1
kind: APIService
metadata:
  name: v1beta1.custom.metrics.k8s.io
spec:
  group: custom.metrics.k8s.io
  version: v1beta1
  service:
    name: api-svc
    namespace: prod
`
	// 1. Test ParseKubernetesManifests (discover k8s --file)
	parsed, err := discovery.ParseKubernetesManifests([]byte(manifests), "")
	if err != nil {
		t.Fatalf("ParseKubernetesManifests failed on JSON patch + manifests: %v", err)
	}
	if !slices.ContainsFunc(parsed.Warnings, func(w string) bool { return strings.Contains(w, "non-object YAML") }) {
		t.Fatalf("expected warning for skipped non-mapping YAML doc, got %v", parsed.Warnings)
	}
	rawJSON, _ := json.Marshal(parsed)
	if strings.Contains(string(rawJSON), "top-secret-value") || strings.Contains(string(rawJSON), "scheduler-cfg") {
		t.Fatalf("mounted ConfigMap secret or name leaked into output: %s", rawJSON)
	}
	hasEdge := func(edges []domain.InferredDepInfo, consumer, producer, source string) bool {
		return slices.ContainsFunc(edges, func(e domain.InferredDepInfo) bool {
			return e.Consumer == consumer && e.Producer == producer && e.Source == source
		})
	}
	if !hasEdge(parsed.Edges, "scheduler", "prometheus-k8s", "kubernetes:args") {
		t.Fatalf("missing container args edge to prometheus-k8s: %+v", parsed.Edges)
	}
	if !hasEdge(parsed.Edges, "scheduler", "api", "kubernetes:configmap") || !hasEdge(parsed.Edges, "scheduler", "metrics-collector", "kubernetes:configmap") {
		t.Fatalf("missing mounted ConfigMap edges: %+v", parsed.Edges)
	}
	if !hasEdge(parsed.Edges, "api", "ext-auth", "kubernetes:security-policy") {
		t.Fatalf("missing Envoy SecurityPolicy extAuth edge: %+v", parsed.Edges)
	}
	var apiNode *domain.InfraNode
	for i := range parsed.Nodes {
		if parsed.Nodes[i].Name == "api" {
			apiNode = &parsed.Nodes[i]
		}
		if parsed.Nodes[i].Name == "metrics-collector" && parsed.Nodes[i].Kind != domain.NodeExternal {
			t.Fatalf("expected otel collector to be NodeExternal, got %+v", parsed.Nodes[i])
		}
	}
	if apiNode == nil || apiNode.RuntimeNeeds == nil || !slices.Contains(apiNode.RuntimeNeeds.ExposedRoutes, "POST /mutate-v1-pod") {
		t.Fatalf("missing admission webhook exposed route on api: %+v", apiNode)
	}
	if !slices.Contains(apiNode.Tags, "apiservice:v1beta1.custom.metrics.k8s.io") {
		t.Fatalf("missing APIService linkage tag on api: %+v", apiNode.Tags)
	}

	// 2. Test AutoDetect (repo scan) on the same manifests
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "k8s/stack.yaml"), manifests)
	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !hasEdge(res.Dependencies, "scheduler", "prometheus-k8s", "kubernetes:args") {
		t.Fatalf("repo scan missing args edge: %+v", res.Dependencies)
	}
	if !hasEdge(res.Dependencies, "scheduler", "api", "kubernetes:configmap") || !hasEdge(res.Dependencies, "scheduler", "metrics-collector", "kubernetes:configmap") {
		t.Fatalf("repo scan missing mounted ConfigMap edges: %+v", res.Dependencies)
	}
	if !hasEdge(res.Dependencies, "api", "ext-auth", "kubernetes:security-policy") {
		t.Fatalf("repo scan missing SecurityPolicy edge: %+v", res.Dependencies)
	}
	hasHTTPRouteEP := slices.ContainsFunc(res.Endpoints, func(ep discovery.DiscoveredEndpoint) bool {
		return ep.ServiceName == "api" && ep.Host == "api.example.org" && ep.BasePath == "/v1" && ep.Source == "kubernetes"
	})
	hasAPIServiceEP := slices.ContainsFunc(res.Endpoints, func(ep discovery.DiscoveredEndpoint) bool {
		return ep.ServiceName == "api" && ep.BasePath == "/apis/custom.metrics.k8s.io/v1beta1" && ep.Source == "kubernetes"
	})
	if !hasHTTPRouteEP || !hasAPIServiceEP {
		t.Fatalf("missing HTTPRoute or APIService endpoint: %+v", res.Endpoints)
	}
	var foundWebhookRoute bool
	for _, s := range res.Services {
		if s.Name == "api" && s.RuntimeNeeds != nil && slices.Contains(s.RuntimeNeeds.ExposedRoutes, "POST /mutate-v1-pod") {
			foundWebhookRoute = true
		}
	}
	if !foundWebhookRoute {
		t.Fatalf("repo scan missing webhook exposed route on api: %+v", res.Services)
	}
}

func TestKubernetesReconciliationAliasesAndThirdPartyAddons(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "orders/pyproject.toml"), "[project]\nname = \"orders\"\ndependencies = [\"uvicorn\"]\n")
	mustWriteFile(t, filepath.Join(root, "orders/main.py"), "from fastapi import FastAPI\napp = FastAPI()\n@app.get('/v1/orders')\ndef list_orders(): pass\n")
	mustWriteFile(t, filepath.Join(root, "k8s/deployments/orders-api.yaml"), `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: orders-api
  namespace: prod
spec:
  template:
    metadata:
      labels: { app: orders-api }
    spec:
      containers:
      - name: orders
        image: acme/orders:1.0
        env:
        - name: PAYMENTS_URL
          value: http://payments-svc:8080
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: payments
  namespace: prod
spec:
  template:
    metadata:
      labels: { app: payments }
    spec:
      containers:
      - name: payments
        image: acme/payments:1.0
`)
	mustWriteFile(t, filepath.Join(root, "k8s/services/services.yaml"), `
apiVersion: v1
kind: Service
metadata:
  name: orders-service
  namespace: prod
spec:
  selector: { app: orders-api }
---
apiVersion: v1
kind: Service
metadata:
  name: payments-svc
  namespace: prod
spec:
  selector: { app: payments }
`)
	mustWriteFile(t, filepath.Join(root, "k8s/addons/cluster-addons.yaml"), `
apiVersion: apps/v1
kind: Deployment
metadata: { name: kube-state-metrics, namespace: monitoring }
spec: { template: { spec: { containers: [{ name: ksm, image: registry.k8s.io/kube-state-metrics/kube-state-metrics:v2.12.0 }] } } }
---
apiVersion: apps/v1
kind: DaemonSet
metadata: { name: node-exporter, namespace: monitoring }
spec: { template: { spec: { containers: [{ name: ne, image: quay.io/prometheus/node-exporter:v1.8.0 }] } } }
---
apiVersion: apps/v1
kind: Deployment
metadata: { name: otel-col, namespace: monitoring }
spec: { template: { spec: { containers: [{ name: otel, image: otel/opentelemetry-collector-contrib:0.99.0 }] } } }
---
apiVersion: apps/v1
kind: DaemonSet
metadata: { name: fluent-bit, namespace: logging }
spec: { template: { spec: { containers: [{ name: fb, image: fluent/fluent-bit:3.0 }] } } }
---
apiVersion: apps/v1
kind: DaemonSet
metadata: { name: vector, namespace: logging }
spec: { template: { spec: { containers: [{ name: vec, image: timberio/vector:0.37.0 }] } } }
---
apiVersion: apps/v1
kind: Deployment
metadata: { name: cert-manager, namespace: cert-manager }
spec: { template: { spec: { containers: [{ name: cm, image: quay.io/jetstack/cert-manager-controller:v1.14.0 }] } } }
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]domain.DiscoveredService{}
	for _, s := range res.Services {
		byName[s.Name] = s
	}
	if _, exists := byName["orders-service"]; exists {
		t.Fatalf("orders-service should collapse into ServiceAliases, not emit a separate node: %+v", res.Services)
	}
	if _, exists := byName["orders-api"]; exists {
		t.Fatalf("orders-api should reconcile into canonical orders service: %+v", res.Services)
	}
	orders, ok := byName["orders"]
	if !ok {
		t.Fatalf("missing canonical orders service: %+v", res.Services)
	}
	if !slices.Contains(orders.ServiceAliases, "orders-api") || !slices.Contains(orders.ServiceAliases, "orders-service") {
		t.Fatalf("expected orders-api and orders-service aliases on orders, got %v", orders.ServiceAliases)
	}
	hasPayEdge := slices.ContainsFunc(res.Dependencies, func(d domain.InferredDepInfo) bool {
		return d.Consumer == "orders" && d.Producer == "payments" && d.Source == "kubernetes:env"
	})
	if !hasPayEdge {
		t.Fatalf("expected merged K8s env edge orders -> payments, got %+v", res.Dependencies)
	}
	for _, addon := range []string{"kube-state-metrics", "node-exporter", "otel-col", "fluent-bit", "vector", "cert-manager"} {
		svc, ok := byName[addon]
		if !ok || svc.Kind != domain.NodeExternal {
			t.Fatalf("expected %q to be classified as NodeExternal, got %+v", addon, svc)
		}
	}
}

func TestGeneratedGoProtobufFilesSkippedForGRPCRoutes(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "services/client/go.mod"), "module example.org/client\n")
	mustWriteFile(t, filepath.Join(root, "services/client/main.go"), "package main\nfunc main() {}\n")
	mustWriteFile(t, filepath.Join(root, "services/client/gen/catalog.pb.go"), "package gen\nfunc RegisterCatalogServer(s any, srv any) {}\n")
	mustWriteFile(t, filepath.Join(root, "services/client/gen/billing_grpc.pb.go"), "package gen\nfunc RegisterBillingServer(s any, srv any) {}\n")
	mustWriteFile(t, filepath.Join(root, "services/client/gen/custom.go"), "// Code generated by protoc-gen-go. DO NOT EDIT.\npackage gen\nfunc RegisterPaymentsServer(s any, srv any) {}\n")

	mustWriteFile(t, filepath.Join(root, "services/orders/go.mod"), "module example.org/orders\n")
	mustWriteFile(t, filepath.Join(root, "services/orders/main.go"), "package main\nfunc main() { RegisterOrdersServer(s, impl) }\n")

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Services {
		if s.Name == "client" && s.RuntimeNeeds != nil && len(s.RuntimeNeeds.ExposedRoutes) > 0 {
			t.Fatalf("generated protobuf files caused client to falsely expose GRPC routes: %v", s.RuntimeNeeds.ExposedRoutes)
		}
		if s.Name == "orders" {
			if s.RuntimeNeeds == nil || !slices.Contains(s.RuntimeNeeds.ExposedRoutes, "GRPC Orders") {
				t.Fatalf("real Go gRPC server registration not detected: %+v", s.RuntimeNeeds)
			}
		}
	}
}

func TestNestedGoModulesAndMultiCmdInternalOwnership(t *testing.T) {
	// 1. Nested Go modules inside claimed service dirs
	nestedRoot := t.TempDir()
	mustWriteFile(t, filepath.Join(nestedRoot, "control-plane/go.mod"), "module example.org/control-plane\n")
	mustWriteFile(t, filepath.Join(nestedRoot, "control-plane/main.go"), "package main\nfunc main() {}\n")
	mustWriteFile(t, filepath.Join(nestedRoot, "control-plane/workflow-engine/go.mod"), "module example.org/workflow-engine\n")
	mustWriteFile(t, filepath.Join(nestedRoot, "control-plane/workflow-engine/main.go"), "package main\nfunc main() { http.HandleFunc(\"GET /v1/workflows\", h) }\n")
	mustWriteFile(t, filepath.Join(nestedRoot, "data-plane/go.mod"), "module example.org/data-plane\n")
	mustWriteFile(t, filepath.Join(nestedRoot, "data-plane/Dockerfile"), "FROM scratch\n")
	mustWriteFile(t, filepath.Join(nestedRoot, "data-plane/cmd/collector/go.mod"), "module example.org/collector\n")
	mustWriteFile(t, filepath.Join(nestedRoot, "data-plane/cmd/collector/Dockerfile"), "FROM scratch\n")

	nestedRes, err := discovery.AutoDetect(nestedRoot, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkMarkerNames(t, nestedRes, "collector", "control-plane", "data-plane", "workflow-engine")
	if nestedRes.RouteLocations["workflow-engine"]["GET /v1/workflows"] == "" {
		t.Fatalf("nested Go module lost route ownership: %+v", nestedRes.RouteLocations)
	}

	// 2. Multi-cmd Go module internal/ attribution (single-repo AND workspace)
	root := t.TempDir()
	platformDir := filepath.Join(root, "platform")
	peersDir := filepath.Join(root, "peers")

	mustWriteFile(t, filepath.Join(platformDir, "go.mod"), "module example.org/platform\n")
	mustWriteFile(t, filepath.Join(platformDir, "cmd/api/main.go"), `package main
import (
	_ "example.org/platform/internal/orders"
	_ "example.org/platform/internal/shared"
)
func main() {}
`)
	mustWriteFile(t, filepath.Join(platformDir, "cmd/worker/main.go"), `package main
import (
	_ "example.org/platform/internal/jobs"
	_ "example.org/platform/internal/shared"
)
func main() {}
`)
	mustWriteFile(t, filepath.Join(platformDir, "internal/orders/client.go"), `package orders
import "net/http"
func Charge() { _, _ = http.Get("http://billing/v1/charge") }
`)
	mustWriteFile(t, filepath.Join(platformDir, "internal/jobs/client.go"), `package jobs
import "net/http"
func Send() { _, _ = http.Get("http://mailer/v1/send") }
`)
	mustWriteFile(t, filepath.Join(platformDir, "internal/shared/client.go"), `package shared
import "net/http"
func Verify() { _, _ = http.Get("http://auth/v1/verify") }
`)
	mustWriteFile(t, filepath.Join(platformDir, "internal/orphan/client.go"), `package orphan
import "net/http"
func Log() { _, _ = http.Get("http://audit/v1/log") }
`)

	for _, peer := range []struct{ name, route string }{
		{"billing", "/v1/charge"},
		{"mailer", "/v1/send"},
		{"auth", "/v1/verify"},
		{"audit", "/v1/log"},
	} {
		mustWriteFile(t, filepath.Join(peersDir, "services/"+peer.name+"/routes.ts"), `app.get("`+peer.route+`", handler)`)
	}

	wsRes, err := discovery.AutoDetectWorkspace([]string{platformDir, peersDir}, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	hasCall := func(consumer, producer, op string) bool {
		return slices.ContainsFunc(wsRes.Dependencies, func(d domain.InferredDepInfo) bool {
			return d.Consumer == consumer && d.Producer == producer && d.OperationKey == op
		})
	}
	if !hasCall("api", "billing", "GET /v1/charge") || hasCall("worker", "billing", "GET /v1/charge") {
		t.Fatalf("expected unique internal/orders call attributed only to api: %+v", wsRes.Dependencies)
	}
	if !hasCall("worker", "mailer", "GET /v1/send") || hasCall("api", "mailer", "GET /v1/send") {
		t.Fatalf("expected unique internal/jobs call attributed only to worker: %+v", wsRes.Dependencies)
	}
	if !hasCall("api", "auth", "GET /v1/verify") || !hasCall("worker", "auth", "GET /v1/verify") {
		t.Fatalf("expected shared internal/shared call attributed to importing services: %+v", wsRes.Dependencies)
	}
	if !hasCall("platform", "audit", "GET /v1/log") {
		t.Fatalf("expected unreferenced internal/orphan call attributed to module fallback 'platform': %+v", wsRes.Dependencies)
	}
}

func TestSkipVersionedDocsOpenAPIAndYttTemplates(t *testing.T) {
	const spec = "openapi: 3.0.3\ninfo: {title: Demo, version: '1.0'}\npaths:\n  /v1/items:\n    get: {}\n"
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "api/openapi.yaml"), spec)
	mustWriteFile(t, filepath.Join(root, "docs/openapi.yaml"), spec)
	mustWriteFile(t, filepath.Join(root, "docs/v1/openapi.yaml"), spec)
	mustWriteFile(t, filepath.Join(root, "docs/archive/v2.11/openapi.json"), `{"openapi":"3.0.3","info":{"title":"Old","version":"2.11"},"paths":{"/old":{"get":{}}}}`)
	mustWriteFile(t, filepath.Join(root, "docs/v1.0/legacy.yaml"), spec)
	mustWriteFile(t, filepath.Join(root, "templates/service.ytt.yaml"), spec)
	mustWriteFile(t, filepath.Join(root, "templates/other.ytt.yml"), spec)

	scanned, err := discovery.ScanDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	var scanPaths []string
	for _, sp := range scanned.Specs {
		scanPaths = append(scanPaths, filepath.ToSlash(sp.RelPath))
	}
	slices.Sort(scanPaths)
	if !slices.Equal(scanPaths, []string{"api/openapi.yaml", "docs/openapi.yaml"}) {
		t.Fatalf("ScanDirectory kept archived or ytt specs: %v", scanPaths)
	}

	detected, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var detPaths []string
	for _, sp := range detected.Specs {
		detPaths = append(detPaths, sp.RelPath)
	}
	slices.Sort(detPaths)
	if !slices.Equal(detPaths, []string{"api/openapi.yaml", "docs/openapi.yaml"}) {
		t.Fatalf("AutoDetect kept archived or ytt specs: %v", detPaths)
	}
}

func TestExcludeTestRunnerConfigsAndCORSEnvVars(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "docker-compose.yml"), `
services:
  backend:
    build: ./backend
    environment:
      CORS_ORIGINS: http://web:3000
      ALLOW_ORIGINS: http://web:3000
      WEB_HOST: http://web:3000
      PAYMENTS_URL: http://payments:8080
  web:
    build: ./web
  payments:
    build: ./payments
`)
	mustWriteFile(t, filepath.Join(root, "backend/main.py"), `
import os
import httpx
from fastapi import FastAPI
from fastapi.middleware.cors import CORSMiddleware

app = FastAPI()
app.add_middleware(
    CORSMiddleware,
    allow_origins=[os.getenv("WEB_HOST"), os.getenv("CORS_ORIGINS")],
)

def charge():
    httpx.post(os.getenv("PAYMENTS_URL") + "/v1/charge")
`)
	mustWriteFile(t, filepath.Join(root, "web/package.json"), `{"name":"web","scripts":{"dev":"vite"}}`)
	mustWriteFile(t, filepath.Join(root, "web/playwright.config.ts"), `export default { use: { baseURL: "http://payments:8080" } }`)
	mustWriteFile(t, filepath.Join(root, "web/cypress.config.js"), `module.exports = { baseUrl: "http://payments:8080" }`)
	mustWriteFile(t, filepath.Join(root, "web/vitest.config.ts"), `fetch("http://payments:8080/v1/charge")`)
	mustWriteFile(t, filepath.Join(root, "web/jest.config.mjs"), `fetch("http://payments:8080/v1/charge")`)
	mustWriteFile(t, filepath.Join(root, "payments/routes.ts"), `app.post("/v1/charge", handler)`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range res.Dependencies {
		if dep.Consumer == "backend" && dep.Producer == "web" {
			t.Fatalf("CORS env var produced bogus runtime dependency to web: %+v", dep)
		}
		if dep.Consumer == "web" && dep.Producer == "payments" {
			t.Fatalf("test runner config produced bogus runtime dependency: %+v", dep)
		}
	}
	hasPayments := slices.ContainsFunc(res.Dependencies, func(d domain.InferredDepInfo) bool {
		return d.Consumer == "backend" && d.Producer == "payments"
	})
	if !hasPayments {
		t.Fatalf("expected real backend -> payments dependency to remain: %+v", res.Dependencies)
	}
}

func TestSuppressRedundantWildcardEdgesPreservesDeclaredAndUnmatched(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "services/orders/routes.ts"), `app.get("/v1/orders", listOrders)`)
	mustWriteFile(t, filepath.Join(root, "services/billing/routes.ts"), `app.get("/v1/invoices", listInvoices)`)
	mustWriteFile(t, filepath.Join(root, "services/web/tessera.yaml"), `
service: web
dependencies:
  - service: orders
`)
	mustWriteFile(t, filepath.Join(root, "services/web/client.ts"), `
const orders = process.env.ORDERS_URL
const billing = process.env.BILLING_URL
fetch(orders + "/v1/orders")
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range res.Dependencies {
		got = append(got, d.Consumer+" -> "+d.Producer+" "+d.Source+" "+d.OperationKey)
	}
	want := []string{
		"web -> billing code:env *",
		"web -> orders tessera.yaml *",
		"web -> orders code:http GET /v1/orders",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected dependencies:\ngot:  %v\nwant: %v", got, want)
	}
}
