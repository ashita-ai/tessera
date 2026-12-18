package topology

import (
	"encoding/binary"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestSplitBatchCorrelation(t *testing.T) {
	for _, tc := range []struct {
		name              string
		serverFirst, peer bool
	}{
		{"client first", false, false},
		{"server first", true, false},
		{"server before peer hint", true, true},
		{"immediate peer hint", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, "sqlite://:memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			r := NewOTLPReceiver(st)
			attr := func(k, v string) *commonpb.KeyValue {
				return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
			}
			req := func(name string, span *tracepb.Span) *coltracepb.ExportTraceServiceRequest {
				return &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
					Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{attr("service.name", name)}},
					ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span}}},
				}}}
			}
			trace := []byte("abcdefghijklmnop")
			client := &tracepb.Span{TraceId: trace, SpanId: []byte("12345678"), Kind: tracepb.Span_SPAN_KIND_CLIENT, Name: "GET /orders"}
			if tc.peer {
				client.Attributes = []*commonpb.KeyValue{attr("peer.service", "orders")}
			}
			server := &tracepb.Span{TraceId: trace, SpanId: []byte("87654321"), ParentSpanId: client.SpanId, Kind: tracepb.Span_SPAN_KIND_SERVER, Name: "GET /orders?secret=hidden", StartTimeUnixNano: 1e9, EndTimeUnixNano: 1025e6, Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}}
			a, b := req("gateway", client), req("orders", server)
			if tc.serverFirst {
				a, b = b, a
			}
			s1, err := r.IngestRequest(ctx, a)
			if err != nil {
				t.Fatal(err)
			}
			s2, err := r.IngestRequest(ctx, b)
			if err != nil {
				t.Fatal(err)
			}
			if s1.EdgesRecorded+s2.EdgesRecorded != 1 || s1.OperationsRecorded+s2.OperationsRecorded != 1 {
				t.Fatalf("batch counts: %+v %+v", s1, s2)
			}
			deps, err := st.ListDependencies(ctx, "", "")
			if err != nil || len(deps) != 1 || deps[0].CallCount != 1 || deps[0].OperationKey != "GET /orders" {
				t.Fatalf("invalid correlations: %+v, %v", deps, err)
			}
			if (!tc.peer || tc.serverFirst) && (deps[0].LatencyP99Ms != 25 || deps[0].ErrorCount != 1) {
				t.Fatalf("lost server metrics: %+v", deps[0])
			}
			want := int64(1)
			if tc.peer && !tc.serverFirst {
				// A precise peer reported immediately has no retained parent.
				want = 0
			}
			if at := deps[0].LastLinkedAt; (want == 0 && at != nil) || (want == 1 && (at == nil || at.UnixNano() != int64(server.EndTimeUnixNano))) {
				t.Fatalf("unexpected linked server end time %v", at)
			}
			if deps[0].LinkedServerSpans != want {
				t.Fatalf("client hint credited as a pair or link lost: %+v", deps[0])
			}
			ops, err := st.ListAllObservedOperations(ctx)
			if err != nil || len(ops) != 1 || ops[0].CallCount != 1 {
				t.Fatalf("invalid observed counts %+v, %v", ops, err)
			}
		})
	}
}

func TestPendingCallLifetimeCapacityAndIdentity(t *testing.T) {
	key := func(i int) spanKey {
		var id [8]byte
		binary.BigEndian.PutUint64(id[:], uint64(i))
		return spanKey{"abcdefghijklmnop", string(id[:])}
	}
	now := time.Now()
	var cache callCache
	for _, sp := range []spanInfo{{key: key(0)}, {key: spanKey{"other", "12345678"}}, {key: key(1), operationKey: strings.Repeat("x", 2049)}} {
		cache.match(sp, false, now)
	}
	if len(cache.index) != 0 {
		t.Fatal("cached an invalid or oversized span")
	}
	for i := 1; i <= pendingCallLimit+1; i++ {
		cache.match(spanInfo{key: key(i)}, false, now)
	}
	if len(cache.index) != pendingCallLimit || cache.index[key(1)] != nil {
		t.Fatal("oldest pending call was not evicted")
	}
	foreign := key(2)
	foreign.traceID = "ponmlkjihgfedcba"
	if _, result := cache.match(spanInfo{parent: foreign}, true, now); result == matched {
		t.Fatal("matched different traces")
	}
	if _, result := cache.match(spanInfo{parent: key(3)}, true, now.Add(pendingCallWindow)); result == matched || len(cache.index) != 1 {
		t.Fatal("matched expired calls")
	}
}

func TestCallCacheConcurrentDelivery(t *testing.T) {
	var cache callCache
	var completed atomic.Int32
	var wg sync.WaitGroup
	for i := 1; i <= 1000; i++ {
		var id [8]byte
		binary.BigEndian.PutUint64(id[:], uint64(i))
		key := spanKey{"abcdefghijklmnop", string(id[:])}
		for _, server := range []bool{false, true} {
			wg.Go(func() {
				if _, ok := cache.match(spanInfo{key: key, parent: key}, server, time.Now()); ok == matched {
					completed.Add(1)
				}
			})
		}
	}
	wg.Wait()
	if completed.Load() != 1000 || len(cache.index) != 0 {
		t.Fatalf("completed %d pending %d", completed.Load(), len(cache.index))
	}
}

func TestClientMethodWaitsForServerRoute(t *testing.T) {
	for _, tc := range []struct {
		name, spanName, address string
		server, validID         bool
		want                    string
	}{
		{"matched", "GET", "127.0.0.1", true, true, "GET /orders/{id}"},
		{"Go otelhttp", "HTTP GET", "127.0.0.1", true, true, "GET /orders/{id}"},
		{"Go otelhttp container", "HTTP GET", "172.17.0.4", true, true, "GET /orders/{id}"},
		{"Go otelhttp ingress", "HTTP GET", "orders.example.org", true, true, "GET /orders/{id}"},
		{"Go otelhttp without server", "HTTP GET", "127.0.0.1", false, true, "*"},
		{"external fallback", "HTTP GET", "orders.example.org", false, true, "*"},
		{"complete external", "GET /orders/7", "orders.example.org", false, true, "GET /orders/7"},
		{"shutdown fallback", "GET", "127.0.0.1", false, true, "*"},
		{"invalid trace fallback", "GET", "127.0.0.1", false, false, "*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, "sqlite://:memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			r := NewOTLPReceiver(st)
			attr := func(k, v string) *commonpb.KeyValue {
				return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
			}
			export := func(name string, span *tracepb.Span) *IngestSummary {
				t.Helper()
				summary, err := r.IngestRequest(ctx, &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
					Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{attr("service.name", name)}},
					ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span}}},
				}}})
				if err != nil {
					t.Fatal(err)
				}
				return summary
			}
			client := &tracepb.Span{
				Kind: tracepb.Span_SPAN_KIND_CLIENT, Name: tc.spanName, SpanId: []byte("12345678"),
				Attributes:        []*commonpb.KeyValue{attr("server.address", tc.address), attr("http.request.method", "GET")},
				StartTimeUnixNano: 1e9, EndTimeUnixNano: 1011e6,
			}
			if tc.validID {
				client.TraceId = []byte("abcdefghijklmnop")
			}
			first := export("checkout", client)
			if (first.EdgesRecorded == 0) != (tc.validID && !strings.Contains(tc.spanName, " /")) {
				t.Fatalf("initial batch %+v", first)
			}
			if err := r.FlushPeerHints(ctx, false); err != nil {
				t.Fatal(err)
			}
			if tc.server {
				second := export("orders", &tracepb.Span{
					Kind: tracepb.Span_SPAN_KIND_SERVER, Name: "GET /orders/{id}", TraceId: client.TraceId, ParentSpanId: client.SpanId,
					Attributes:        []*commonpb.KeyValue{attr("http.request.method", "GET"), attr("url.path", "/orders/24")},
					StartTimeUnixNano: 1e9, EndTimeUnixNano: 1023e6, Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR},
				})
				if second.EdgesRecorded != 1 {
					t.Fatal(second)
				}
			}
			for range 2 {
				if err := r.FlushPeerHints(ctx, true); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := st.ListAllDependencies(ctx)
			if err != nil || len(rows) != 1 || rows[0].OperationKey != tc.want || rows[0].CallCount != 1 {
				t.Fatalf("got %+v %v", rows, err)
			}
			wantName, wantKind := tc.address, domain.NodeService
			if tc.server {
				wantName = "orders"
			} else if tc.address == "orders.example.org" {
				wantKind = domain.NodeExternal
			}
			if producer, err := st.GetService(ctx, rows[0].ProducerServiceID); err != nil || producer.Name != wantName || producer.Kind != wantKind {
				t.Fatalf("producer %+v, %v, want %s (%s)", producer, err, wantName, wantKind)
			}
			if tc.server && (rows[0].ErrorCount != 1 || rows[0].LatencyP99Ms != 23) {
				t.Fatalf("missing server metrics %+v", rows)
			}
			if !tc.server && rows[0].LatencyP99Ms != 11 {
				t.Fatalf("missing client duration %+v", rows)
			}
		})
	}
}

func TestPendingPeerCapacityAndExpiration(t *testing.T) {
	now := time.Now()
	var c callCache
	client := spanInfo{kind: tracepb.Span_SPAN_KIND_CLIENT, operationKey: "POST", protocol: domain.ProtocolOpenAPI,
		service: nodeRef{name: "caller"}, peerService: nodeRef{name: "api"}, peerKind: domain.NodeService}
	for i := 1; i <= peerHintLimit; i++ {
		var id [8]byte
		binary.BigEndian.PutUint64(id[:], uint64(i))
		client.key = spanKey{"abcdefghijklmnop", string(id[:])}
		if _, result := c.match(client, false, now); result != deferredPeer {
			t.Fatalf("entry %d", i)
		}
	}
	client.key.traceID = "ponmlkjihgfedcba"
	if _, result := c.match(client, false, now); result != unmatched {
		t.Fatal("saturated cache must fall back immediately")
	}
	if got := c.takeHints(now.Add(peerHintWindow-time.Second), false); len(got) != 0 {
		t.Fatal("early flush")
	}
	if got := c.takeHints(now.Add(peerHintWindow), false); len(got) != peerHintLimit {
		t.Fatal("lost pending hints", len(got))
	}
	if len(c.hints)+len(c.index) != 0 {
		t.Fatal("pending calls retained")
	}
}

func TestRouteInHTTPSpanName(t *testing.T) {
	attr := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	for _, tc := range []struct{ span, route, want string }{
		{"GET /orders/{id}", "", "GET /orders/{id}"},
		{"GET /orders/{id}", "/orders/{order}", "GET /orders/{order}"},
		{"GET /orders/{id}", "/", "GET /orders/{id}"},
		{"POST /orders/{id}", "/", "GET /"},
		{"GET /items/{id}", "/", "GET /"},
		{"GET /orders/24", "/", "GET /"},
		{"GET /orders/{id}?token=test", "", "GET /orders/24"},
		{"GET /items/{id}", "", "GET /orders/24"},
		{"POST /orders/{id}", "", "GET /orders/24"},
		{"GET /orders/{}", "", "GET /orders/24"},
		{"GET /orders/{id}/items", "", "GET /orders/24"},
		{"HTTP GET", "", "GET /orders/24"},
	} {
		proto, op := extractOperation(tc.span, []*commonpb.KeyValue{
			attr("http.request.method", "GET"), attr("http.target", "/orders/24?filter=blue"), attr("http.route", tc.route),
		})
		if proto != domain.ProtocolOpenAPI || op != tc.want {
			t.Errorf("span %q, route %q: got %s %q, want %q", tc.span, tc.route, proto, op, tc.want)
		}
	}
}

func TestServerLinkRequiresAnIdentifiableParent(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := NewOTLPReceiver(st)
	makeSpan := func(service string, kind tracepb.Span_SpanKind, key spanKey) spanInfo {
		return spanInfo{key: key, kind: kind, service: nodeRef{name: service}, operationKey: "GET /books", protocol: domain.ProtocolOpenAPI}
	}
	clientID := spanKey{"abcdefghijklmnop", "12345678"}
	child := makeSpan("catalog", tracepb.Span_SPAN_KIND_SERVER, spanKey{clientID.traceID, "87654321"})
	child.parent = clientID
	client := makeSpan("store", tracepb.Span_SPAN_KIND_CLIENT, clientID)
	unidentified := child
	unidentified.key.spanID = ""
	self := child
	self.key = clientID
	anonymous := child
	anonymous.parent = spanKey{}
	empty := child
	empty.operationKey = ""
	hint := client
	hint.kind = tracepb.Span_SPAN_KIND_PRODUCER
	hint.peerService = child.service
	hint.peerKind = domain.NodeService
	hint.peerOperation = child.operationKey
	_, err = r.ingestSpans(ctx, []spanInfo{client, child, unidentified, self, anonymous, empty, hint}, map[spanKey]spanInfo{clientID: client})
	if err != nil {
		t.Fatal(err)
	}
	ops, err := st.ListAllObservedOperations(ctx)
	if err != nil || len(ops) != 1 || ops[0].CallCount != 4 {
		t.Fatal(ops, err)
	}
	edges, err := st.ListDependencies(ctx, "", "")
	if err != nil || len(edges) != 1 || edges[0].LinkedServerSpans != 1 {
		t.Fatal(edges, err)
	}
	// Same-batch parent collisions must not select the last service.
	req := &coltracepb.ExportTraceServiceRequest{}
	for _, name := range []string{"one", "two", "catalog"} {
		sp := &tracepb.Span{TraceId: []byte(clientID.traceID), SpanId: []byte(clientID.spanID), Kind: tracepb.Span_SPAN_KIND_CLIENT, Name: "GET /books"}
		if name == "catalog" {
			sp.Kind = tracepb.Span_SPAN_KIND_SERVER
			sp.ParentSpanId = sp.SpanId
			sp.SpanId = []byte(child.key.spanID)
		}
		req.ResourceSpans = append(req.ResourceSpans, &tracepb.ResourceSpans{
			Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: name}}}}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{sp}}},
		})
	}
	summary, err := r.IngestRequest(ctx, req)
	if err != nil || summary.EdgesRecorded != 0 || summary.OperationsRecorded != 1 {
		t.Fatal(summary, err)
	}
}
