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
	if _, matched := cache.match(spanInfo{parent: foreign}, true, now); matched {
		t.Fatal("matched different traces")
	}
	if _, matched := cache.match(spanInfo{parent: key(3)}, true, now.Add(pendingCallWindow)); matched || len(cache.index) != 1 {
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
				if _, ok := cache.match(spanInfo{key: key, parent: key}, server, time.Now()); ok {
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
