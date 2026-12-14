package topology_test

import (
	"strings"
	"testing"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

func TestKubernetesTraceIdentities(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const chart = `kind: DaemonSet
metadata: {name: monitor}
---
kind: Deployment
metadata: {name: orders}
spec:
  template:
    metadata: {labels: {app: api, color: blue}}
---
kind: Deployment
metadata: {name: replacement}
spec:
  template:
    metadata: {labels: {app: api, color: green}}
---
kind: StatefulSet
metadata: {name: data}
spec:
  template:
    metadata: {labels: {app: database}}
    spec:
      containers: [{image: "postgres:16"}]
---
kind: Service
metadata: {name: database}
spec: {selector: {app: database}}
---
kind: Service
metadata: {name: api}
spec: {selector: {app: api, color: blue}}
`
	load := func(ns, raw string) {
		t.Helper()
		res, err := discovery.ParseKubernetesManifests([]byte(raw), ns)
		if err != nil {
			t.Fatal(err)
		}
		if report, err := discovery.ImportInfrastructure(ctx, st, res); err != nil || len(report.Errors) != 0 {
			t.Fatalf("import %v %v", report, err)
		}
	}
	load("east", chart)
	load("west", chart)
	r := topology.NewOTLPReceiver(st)
	export := func(ns, kind, workload string, span *tracepb.Span, newServices int) {
		t.Helper()
		attrs := []*commonpb.KeyValue{strAttr("service.name", "shared-sdk-name"), strAttr("k8s.namespace.name", ns), strAttr("k8s."+kind+".name", workload)}
		got, err := r.IngestRequest(ctx, &coltracepb.ExportTraceServiceRequest{
			ResourceSpans: []*tracepb.ResourceSpans{{
				Resource:   &resourcepb.Resource{Attributes: attrs},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span}}},
			}},
		})
		if err != nil || got.ServicesDiscovered != newServices {
			t.Fatalf("export %v: %+v, %v", span.Name, got, err)
		}
	}
	client := func(host string, attrs ...*commonpb.KeyValue) *tracepb.Span {
		return &tracepb.Span{Kind: tracepb.Span_SPAN_KIND_CLIENT, Name: "GET /orders", Attributes: append(attrs, strAttr("server.address", host))}
	}
	export("west", "daemonset", "monitor", client("api:80"), 0)
	export("west", "daemonset", "monitor", client("API.east.svc.cluster.local.:8080"), 0)
	export("west", "daemonset", "monitor", client("api.east.svc"), 0)
	export("west", "daemonset", "monitor", client("api.east.example.com"), 1)
	export("east", "deployment", "orders", client("database", strAttr("db.system.name", "postgresql"), strAttr("db.operation.name", "select")), 0)

	trace := []byte("abcdefghijklmnop")
	parent := []byte("12345678")
	export("west", "daemonset", "monitor", &tracepb.Span{Kind: tracepb.Span_SPAN_KIND_CLIENT, TraceId: trace, SpanId: parent}, 0)
	export("east", "deployment", "orders", &tracepb.Span{Kind: tracepb.Span_SPAN_KIND_SERVER, TraceId: trace, ParentSpanId: parent, Name: "GET /orders"}, 0)

	load("east", strings.Replace(chart, "selector: {app: api, color: blue}", "selector: {app: api, color: green}", 1))
	export("west", "daemonset", "monitor", client("api.east"), 0)
	load("east", strings.Replace(chart, "selector: {app: api, color: blue}", "selector: {app: api}", 1))
	export("west", "daemonset", "monitor", client("api.east.svc.cluster.local"), 0)
	export("east", "daemonset", "monitor", client("api"), 0)
	export("west", "statefulset", "data", client("api"), 0)

	deps, err := st.ListAllDependencies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{
		"monitor.west orders.west GET /orders":          1,
		"monitor.west orders GET /orders":               3,
		"monitor.west api.east.example.com GET /orders": 1,
		"orders data SELECT":                            1,
		"monitor.west replacement GET /orders":          1,
		"monitor.west api GET /orders":                  1,
		"monitor api GET /orders":                       1,
		"data.west orders.west GET /orders":             1,
	}
	for _, dep := range deps {
		c, err := st.GetService(ctx, dep.ConsumerServiceID)
		if err != nil {
			t.Fatal(err)
		}
		p, err := st.GetService(ctx, dep.ProducerServiceID)
		if err != nil {
			t.Fatal(err)
		}
		key := c.Name + " " + p.Name + " " + dep.OperationKey
		if dep.Source != domain.SourceOTLP || want[key] != dep.CallCount {
			t.Errorf("%s: got %d calls, want %d", key, dep.CallCount, want[key])
		}
		delete(want, key)
	}
	if len(want) > 0 {
		t.Errorf("missing edges %v", want)
	}
}
