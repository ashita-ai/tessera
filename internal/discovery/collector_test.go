package discovery

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCollectorPipelineSelection(t *testing.T) {
	const config = `receivers:
  otlp: {}
exporters:
  otlp_http/remote:
    endpoint: ${env:PRIVATE_ADDRESS}
    headers:
      authorization: secret-value
  otlphttp/local:
    endpoint: https://unrelated.test
    logs_endpoint: https://sink:4318/v1/logs
  otlphttp/unreferenced:
    endpoint: http://sink
  otlp/rpc:
    endpoint: http://sink
service:
  pipelines:
    logs/one:
      receivers: [otlp]
      exporters: [otlphttp/local]
    metrics:
      receivers: [otlp]
      exporters: [otlp_http/remote, otlp/rpc]
    traces:
      receivers: [missing]
      exporters: [otlphttp/local]
`
	var r AutoDetectResult
	r.readCollector("collector.yaml", []byte(config))
	logs, metrics := r.CollectorExports["POST /v1/logs"], r.CollectorExports["POST /v1/metrics"]
	if len(r.CollectorExports) != 2 || len(logs) != 1 || len(metrics) != 1 {
		t.Fatal(r.CollectorExports)
	}
	if v := logs[0]; v.Encoding != "unset" || v.Compression != "unset" || v.CompressionLine != 0 || v.PipelineLine != 19 || v.EndpointLine != 10 || v.RuntimeBase || !v.MayTarget("sink", false) || v.MayTarget("other", true) {
		t.Fatal(v)
	}
	if v := metrics[0]; v.PipelineLine != 22 || v.EndpointLine != 5 || !v.RuntimeBase || !v.MayTarget("sink", true) || v.MayTarget("sink", false) {
		t.Fatal(v)
	}
	raw, err := json.Marshal(r.CollectorExports)
	if err != nil || strings.Contains(string(raw), "PRIVATE") || strings.Contains(string(raw), "sink") || strings.Contains(string(raw), "secret") {
		t.Fatal(string(raw), err)
	}
	for _, bad := range []string{
		config + "---\nother: {}\n",
		strings.Replace(config, "  otlp: {}", "  otlp: {}\n  otlp: {}", 1),
		strings.ReplaceAll(config, "[otlp]", "[]"),
		strings.Replace(config, "[otlphttp/local]", "[otlphttp/local", 1),
		strings.Repeat("#", 512<<10) + config,
	} {
		var invalid AutoDetectResult
		invalid.readCollector("bad.yml", []byte(bad))
		if len(invalid.CollectorExports) != 0 {
			t.Fatalf("%+v", invalid.CollectorExports)
		}
	}
}

func TestCollectorTransportSettings(t *testing.T) {
	const config = `receivers: {otlp: {}}
exporters:
  otlphttp:
    endpoint: https://sink
    compression: none
    encoding: proto
service:
  pipelines:
    logs:
      receivers: [otlp]
      exporters: [otlphttp]
`
	for _, tt := range []struct{ compression, encoding, wantCompression, wantEncoding string }{
		{"none", "proto", "none", "proto"},
		{"gzip", "json", "gzip", "json"},
		{"${env:PRIVATE_COMPRESSION}", "secret", "unknown", "unknown"},
		{"[invalid]", "null", "unknown", "unknown"},
	} {
		data := strings.NewReplacer("none", tt.compression, "proto", tt.encoding).Replace(config)
		var r AutoDetectResult
		r.readCollector("test.yml", []byte(data))
		sites := r.CollectorExports["POST /v1/logs"]
		if len(sites) != 1 {
			t.Fatal(sites)
		}
		v := sites[0]
		if v.Compression != tt.wantCompression || v.Encoding != tt.wantEncoding || v.CompressionLine != 5 || v.EncodingLine != 6 {
			t.Fatalf("%+v", v)
		}
	}
}

func TestCollectorRejectsUnknownDestinationPaths(t *testing.T) {
	for _, endpoint := range []string{
		"logs_endpoint: ${env:DEST}", "logs_endpoint: http://sink/v1/metrics",
		"logs_endpoint: https://sink/v1/logs?token=value", "logs_endpoint: https://user@host/v1/logs",
		"endpoint: http://sink/other", "endpoint: ${env:DEST}/path", "endpoint: ${env:DEST:-http://sink}",
		"endpoint: \"\"", "endpoint: grpc://sink", "endpoint: http://", "endpoint: [http://sink]",
	} {
		config := "receivers: {otlp: {}}\nexporters:\n  otlphttp:\n    " + endpoint + "\nservice:\n  pipelines:\n    logs:\n      receivers: [otlp]\n      exporters: [otlphttp]\n"
		var r AutoDetectResult
		r.readCollector("collector.yaml", []byte(config))
		if len(r.CollectorExports) != 0 {
			t.Error(endpoint)
		}
	}
}
