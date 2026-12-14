package api_test

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

func zipped(t *testing.T, body []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	writer, err := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func sendTrace(t *testing.T, url, media, encoding string, body []byte, want int) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/v1/traces", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", media)
	req.Header.Set("Content-Encoding", encoding)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != want || (want == 200 && !strings.HasPrefix(media, resp.Header.Get("Content-Type"))) {
		t.Fatalf("trace response: %d %q %s (%v)", resp.StatusCode, resp.Header.Get("Content-Type"), data, err)
	}
	return data
}

func TestOTLPSplitAcrossJSONAndBinary(t *testing.T) {
	ts := setupTestServer(t)
	json := []byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"reader"}}]},"scopeSpans":[{"spans":[{
        "traceId":"ABCDEF000123456789abcdef01234567","spanId":"cafE1234ABCDefAB","kind":3,"name":"GET /catalog"
    }]}]}]}`)
	sendTrace(t, ts.URL, "application/json; charset=utf-8", "gzip", zipped(t, json), http.StatusOK)
	traceID, _ := hex.DecodeString("abcdef000123456789abcdef01234567")
	parent, _ := hex.DecodeString("cafe1234abcdefab")
	wire, err := proto.Marshal(&coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "catalog"}}}}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: traceID, ParentSpanId: parent, SpanId: []byte("response"), Kind: tracepb.Span_SPAN_KIND_SERVER, Name: "GET /catalog",
		}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	data := sendTrace(t, ts.URL, "application/x-protobuf", "gzip", zipped(t, wire), http.StatusOK)
	if err := proto.Unmarshal(data, &coltracepb.ExportTraceServiceResponse{}); err != nil {
		t.Fatalf("invalid OTLP response: %v", err)
	}
	_, out := doJSON(t, http.MethodGet, ts.URL+"/api/v1/dependencies", nil)
	deps, _ := out["dependencies"].([]any)
	if len(deps) != 1 || deps[0].(map[string]any)["operation_key"] != "GET /catalog" {
		t.Fatalf("missing linked operation: %+v", out)
	}
}

func TestOTLPRejectsInvalidOrOversizedContent(t *testing.T) {
	ts := setupTestServer(t)
	sendTrace(t, ts.URL, "application/json", "br", []byte("{}"), http.StatusUnsupportedMediaType)
	sendTrace(t, ts.URL, "application/json", "gzip", []byte("invalid"), http.StatusBadRequest)
	sendTrace(t, ts.URL, "application/json", "gzip", zipped(t, bytes.Repeat([]byte{' '}, (16<<20)+1)), http.StatusRequestEntityTooLarge)
	raw := []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","name":"sensitive-value"}]}]}]}`)
	if data := sendTrace(t, ts.URL, "application/json", "identity", raw, http.StatusBadRequest); bytes.Contains(data, []byte("sensitive-value")) {
		t.Fatalf("leaked request %s", data)
	}
}
