package discovery_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/topology"
)

const repoService = `apiVersion: v1
kind: Service
metadata: {name: shop-public, namespace: retail}
spec: {selector: {app: inventory, track: stable}}
`
const repoWorkload = `apiVersion: apps/v1
kind: Deployment
metadata: {name: stock, namespace: retail}
spec:
  template:
    metadata: {labels: {app: inventory, track: stable}}
    spec: {containers: [{image: stock}]}
`

func TestRepositoryKubernetesAliases(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) { mustWriteFile(t, filepath.Join(root, name), body) }
	for _, dir := range []string{"deploy", "release"} {
		// A checked-in release can repeat the same mapping in different file order.
		write(dir+"/a-service.yaml", repoService)
		write(dir+"/b-app.yaml", repoWorkload)
	}
	write("services/stock/index.js", `app.get("/items/:id", handler)`)
	write("services/web/client.js", `fetch("http://shop-public.retail.svc.cluster.local/items/5")`)
	write("services/cart/client.js", `fetch(process.env.TARGET_URL + "/items/12")`)
	write("services/target/index.js", `app.get("/items/:id", handler)`)
	write("deploy/cart.yaml", `apiVersion: apps/v1
kind: Deployment
metadata: {name: cart, namespace: retail}
spec:
  template:
    spec:
      containers:
      - image: cart
        env: [{name: TARGET_URL, value: "http://shop-public:8000"}]
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: worker, namespace: other}
spec:
  template:
    spec:
      containers:
      - image: worker
        env: [{name: TARGET_URL, value: "http://shop-public:8000"}]
`)
	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var found, cart, envCall, web bool
	for _, node := range res.Services {
		if node.Name == "shop-public" {
			t.Fatal("alias counted as an application")
		}
		if node.Name == "stock" {
			found = slices.Equal(node.ServiceAliases, []string{"shop-public"})
		}
	}
	for _, edge := range res.Dependencies {
		if edge.Producer == "target" || edge.Producer == "shop-public" || edge.Consumer == "worker" {
			t.Fatal(edge)
		}
		if edge.Consumer == "cart" && edge.Producer == "stock" && edge.Source == "kubernetes:env" {
			cart = true
		}
		if edge.Consumer == "cart" && edge.Producer == "stock" && edge.OperationKey == "GET /items/{id}" {
			envCall = true
		}
		if edge.Consumer == "web" && edge.Producer == "stock" && edge.OperationKey == "GET /items/{id}" {
			web = true
		}
	}
	if !found || !cart || !envCall || !web {
		t.Fatalf("alias=%v env=%v operation=%v deps=%+v", found, cart, web, res.Dependencies)
	}
}

func TestRepositoryKubernetesKeepsUncertainServices(t *testing.T) {
	for _, tc := range []struct{ name, path, extra string }{
		{"rollout", "deploy/second.yaml", `apiVersion: apps/v1
kind: StatefulSet
metadata: {name: canary, namespace: retail}
spec: {template: {metadata: {labels: {app: inventory, track: stable}}}}`},
		{"unresolved overlay", "other/service.yaml", repoService},
		{"independent service", "services/shop-public/tessera.yaml", "service: shop-public"},
		{"compose app", "compose.yaml", "services: {shop-public: {image: another}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "deploy", "service.yaml"), repoService)
			mustWriteFile(t, filepath.Join(root, "deploy", "app.yaml"), repoWorkload)
			mustWriteFile(t, filepath.Join(root, tc.path), tc.extra)
			res, err := discovery.AutoDetect(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, node := range res.Services {
				if len(node.ServiceAliases) > 0 {
					t.Fatal(node)
				}
				if node.Name == "shop-public" {
					found = true
				}
			}
			if !found {
				t.Fatal("lost independent Service")
			}
		})
	}
}

func TestRepositoryKubernetesCallerNamespaces(t *testing.T) {
	for _, tc := range []struct {
		name, host string
		namespaces []string
		want       bool
	}{
		{"same namespace alias", "shop-public", []string{"retail"}, true},
		{"other namespace alias", "shop-public", []string{"other"}, false},
		{"same namespace workload", "stock", []string{"retail"}, true},
		{"other namespace workload", "stock", []string{"other"}, false},
		{"ambiguous caller", "shop-public", []string{"retail", "other"}, false},
		{"qualified caller", "shop-public.retail", []string{"other"}, true},
		{"qualified disambiguates", "shop-public.retail.svc", []string{"retail", "other"}, true},
		{"fully qualified", "SHOP-PUBLIC.retail.svc.cluster.local.", []string{"other"}, true},
		{"wrong namespace", "shop-public.other.svc", []string{"retail"}, false},
		{"public suffix", "shop-public.retail.svc.example.net", []string{"retail"}, false},
		{"public two labels", "shop-public.com", []string{"retail"}, false},
		{"unscoped producer", "payments.example", []string{"retail"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(name, src string) { mustWriteFile(t, filepath.Join(root, name), src) }
			write("deploy/service.yaml", repoService)
			write("deploy/stock.yaml", repoWorkload)
			write("services/stock/index.js", `app.get("/items/:id", handler)`)
			write("services/payments/index.js", `app.get("/items/:id", handler)`)
			write("services/web/client.js", `fetch("http://`+tc.host+`/items/7")`)
			for _, ns := range tc.namespaces {
				write("deploy/web-"+ns+".yaml", `apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: `+ns+`}
spec: {template: {spec: {containers: [{image: web}]}}}
`)
			}
			res, err := discovery.AutoDetect(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range res.Dependencies {
				if e.Consumer == "web" && e.Source == "code:http" {
					got = append(got, e.Producer+" "+e.OperationKey)
				}
			}
			var want []string
			if tc.want {
				want = []string{"stock *", "stock GET /items/{id}"}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("caller namespaces %v, host %s: got %v, want %v", tc.namespaces, tc.host, got, want)
			}
		})
	}
}

func TestImportedServiceDNSFollowsCurrentWorkload(t *testing.T) {
	ctx := t.Context()
	st, _, syncer, _ := setupDiscoveryTest(t)
	defer st.Close()
	root := t.TempDir()
	rx := topology.NewOTLPReceiver(st)
	attr := func(key, value string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: key, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: value}}}
	}
	for _, target := range []string{"stock", "newstock"} {
		manifest := strings.Replace(repoWorkload, "name: stock", "name: "+target, 1)
		mustWriteFile(t, filepath.Join(root, "service.yaml"), repoService+"---\n"+manifest+"---\napiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: retail}\n")
		if _, err := syncer.ScanAndImport(ctx, root, "", true, false); err != nil {
			t.Fatal(err)
		}
		attrs := []*commonpb.KeyValue{attr("service.name", "web")}
		span := &tracepb.Span{Name: "GET /items/7", Kind: tracepb.Span_SPAN_KIND_CLIENT,
			Attributes: []*commonpb.KeyValue{attr("server.address", "shop-public.retail.svc.cluster.local")}}
		got, err := rx.IngestRequest(ctx, &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: attrs}, ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span}}},
		}}})
		if err != nil || got.ServicesDiscovered != 0 {
			t.Fatalf("duplicate peer: %+v %v", got, err)
		}
		graph, err := topology.NewGraphBuilder(st).BuildServiceGraph(ctx, "", "")
		if err != nil {
			t.Fatal(err)
		}
		matched := false
		for _, node := range graph.Nodes {
			if slices.Contains(node.ServiceAliases, "shop-public") != (node.Name == target) {
				t.Fatalf("stale alias: %+v", node)
			}
		}
		for _, edge := range graph.Edges {
			if edge.ConsumerName == "web" && edge.ProducerName == target && edge.TotalCalls == 1 {
				matched = true
			}
		}
		if !matched {
			t.Fatalf("wrong trace destination: %+v", graph.Edges)
		}
	}
}

// During a rollout, a Service can select a replacement deployment while
// the previous workload still owns its source, name and contracts.
func TestRepositoryKubernetesSelectorOverridesWorkloadName(t *testing.T) {
	ctx := t.Context()
	st, _, syncer, _ := setupDiscoveryTest(t)
	root := t.TempDir()
	write := func(name, body string) { mustWriteFile(t, filepath.Join(root, name), body) }
	for _, name := range []string{"orders", "orders-next"} {
		write("services/"+name+"/server.js", `app.get("/items/:id", read); app.post("/items", create)`)
	}
	write("services/web/client.js", `fetch("http://orders/items/7");
fetch(process.env.ORDERS_URL + "/items", {method:"POST"})`)
	write("services/tool/client.js", `fetch("http://orders.store.svc.cluster.local/items/8")`)
	const workloads = `apiVersion: apps/v1
kind: Deployment
metadata: {name: orders, namespace: store}
spec: {template: {metadata: {labels: {release: blue}}}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: orders-next, namespace: store}
spec: {template: {metadata: {labels: {release: green}}}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: store}
spec:
  template:
    spec:
      containers:
      - image: web
        env: [{name: ORDERS_URL, value: "http://orders:8080"}]
---
apiVersion: v1
kind: Service
metadata: {name: orders, namespace: store}
spec: {selector: {release: COLOR}}
`
	for _, tc := range []struct{ color, target string }{
		{"blue", "orders"},
		{"green", "orders-next"},
		{"blue", "orders"},
	} {
		write("deploy/app.yaml", strings.Replace(workloads, "COLOR", tc.color, 1))
		scan, err := syncer.ScanAndImport(ctx, root, "", true, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, svc := range scan.Services {
			if svc.Name == "orders" || svc.Name == "orders-next" {
				if svc.RootPath != "services/"+svc.Name {
					t.Fatalf("lost source ownership: %+v", svc)
				}
			}
		}
		target, err := st.GetServiceByName(ctx, tc.target, "production")
		if err != nil {
			t.Fatal(err)
		}
		binding, err := st.GetKubernetesBinding(ctx, domain.KubernetesResource{Kind: "Service", Name: "orders", Namespace: "store"})
		if err != nil || binding.ID != target.ID {
			t.Fatalf("selector %s: binding %+v, %v", tc.color, binding, err)
		}
		want := map[string]bool{
			"web *": true, "web GET /items/{id}": true, "web POST /items": true,
			"tool *": true, "tool GET /items/{id}": true,
		}
		deps, err := st.ListAllDependencies(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, dep := range deps {
			c, err := st.GetService(ctx, dep.ConsumerServiceID)
			if err != nil {
				t.Fatal(err)
			}
			key := c.Name + " " + dep.OperationKey
			if dep.ProducerServiceID != target.ID || !want[key] {
				t.Fatalf("%s: unexpected %s -> %s, want only %s", tc.color, key, dep.ProducerServiceID, target.Name)
			}
			delete(want, key)
		}
		if len(want) > 0 {
			t.Fatalf("%s: missing routes to %s: %v", tc.color, target.Name, want)
		}
	}
}

func TestRepositoryKubernetesReconcilesNestedParentSubservice(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) { mustWriteFile(t, filepath.Join(root, name), body) }

	write("k8s/deployments.yaml", `apiVersion: apps/v1
kind: Deployment
metadata: { name: acme-api, namespace: prod }
spec:
  template:
    metadata: { labels: { app: acme-api } }
    spec:
      containers:
        - name: api
          image: acme/api:latest
---
apiVersion: v1
kind: Service
metadata: { name: acme-api, namespace: prod }
spec:
  selector: { app: acme-api }
---
apiVersion: apps/v1
kind: Deployment
metadata: { name: acme-api-worker, namespace: prod }
spec:
  template:
    metadata: { labels: { app: acme-api-worker } }
    spec:
      containers:
        - name: worker
          image: acme/worker:latest
          env:
            - name: API_URL
              value: http://acme-api:8080
---
apiVersion: v1
kind: Service
metadata: { name: acme-api-worker, namespace: prod }
spec:
  selector: { app: acme-api-worker }
`)
	write("acme-api/go.mod", "module example.com/acme-api\ngo 1.23\n")
	write("acme-api/main.go", `package main
import "net/http"
func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/jobs", func(w http.ResponseWriter, r *http.Request) {})
}
`)
	write("acme-api/worker/go.mod", "module example.com/acme-api/worker\ngo 1.23\n")
	write("acme-api/worker/main.go", `package main
import "net/http"
func main() {
	http.NewRequest("POST", "http://acme-api/v1/jobs", nil)
}
`)
	// Negative control: unrelated nested module must stay separate.
	write("other-app/helper/go.mod", "module example.com/other-app/helper\ngo 1.23\n")
	write("other-app/helper/main.go", "package main\nfunc main() {}\n")

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatalf("AutoDetect failed: %v", err)
	}
	byName := map[string]domain.DiscoveredService{}
	for _, s := range res.Services {
		byName[s.Name] = s
	}
	if _, split := byName["worker"]; split {
		t.Fatalf("expected nested worker to reconcile into acme-api-worker, but split node 'worker' remained: %+v", res.Services)
	}
	w, ok := byName["acme-api-worker"]
	if !ok {
		t.Fatalf("missing reconciled acme-api-worker service: %+v", res.Services)
	}
	if w.RootPath != "acme-api/worker" || w.Language != "go" {
		t.Fatalf("acme-api-worker = %+v, want RootPath=acme-api/worker Language=go", w)
	}
	if _, ok := byName["helper"]; !ok {
		t.Fatalf("unrelated module helper should remain separate: %+v", res.Services)
	}
	linked := false
	for _, d := range res.Dependencies {
		if d.Consumer == "acme-api-worker" && d.Producer == "acme-api" && d.OperationKey == "POST /v1/jobs" {
			linked = true
		}
	}
	if !linked {
		t.Fatalf("expected acme-api-worker -> acme-api POST /v1/jobs edge, got %+v", res.Dependencies)
	}
}
