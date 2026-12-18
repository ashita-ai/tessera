package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestCollectorExportsAreHintsOnly(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/gateway/main.go", `package main
func main(){
 mux.HandleFunc("POST /v1/logs", logs)
 mux.HandleFunc("POST /v1/metrics", metrics)
 mux.HandleFunc("POST /v1/traces", traces)
}`)
	const file = "config/collector.yaml"
	const config = `receivers:
  otlp: {}
exporters:
  otlphttp/out:
    endpoint: ${env:PRIVATE_DEST}
    compression: none
    encoding: proto
    headers: {Authorization: hiddenvalue}
service:
  pipelines:
    logs:
      receivers: [otlp]
      exporters: [otlphttp/out]
    metrics:
      receivers: [otlp]
      exporters: [otlphttp/out]
`
	p.write(file, config)
	p.save()
	p.write("revision", "2")
	head := p.save()
	p.write(file, strings.Replace(config, "logs:", "traces:", 1))
	replies := localSession(t, p.dir, []string{
		`{"name":"tessera_preflight","arguments":{"file":"config/collector.yaml","line":13}}`,
		`{"name":"tessera_preflight","arguments":{"file":"config/collector.yaml","line":5}}`,
		`{"name":"tessera_preflight","arguments":{"file":"config/collector.yaml","line":6}}`,
		`{"name":"tessera_preflight","arguments":{"file":"config/collector.yaml","line":7}}`,
		`{"name":"tessera_context","arguments":{"query":"config/collector.yaml"}}`,
		`{"name":"tessera_context","arguments":{"traffic":[{"route":"POST /v1/logs","status":503,"count":9}],"previous_traffic":[{"route":"POST /v1/traces","status":200,"count":2}]}}`,
	}, "--head", head)
	var one, both, compression, encoding localreview.PreflightReport
	var index localreview.CheckoutContext
	var report localreview.TrafficComparison
	for i, dst := range []any{&one, &both, &compression, &encoding, &index, &report} {
		r := replies[i].Result
		raw := string(r.Structured)
		if r.Failed || json.Unmarshal(r.Structured, dst) != nil || strings.Contains(raw, "PRIVATE_DEST") || strings.Contains(raw, "hiddenvalue") {
			t.Fatal(i, raw)
		}
	}
	if one.Impact == nil || one.Impact.Total != 1 || both.Impact == nil || both.Impact.Total != 2 || len(index.Results) != 2 {
		t.Fatal(one, both, index)
	}
	for _, setting := range []localreview.PreflightReport{compression, encoding} {
		if setting.Impact == nil || setting.Impact.Total != 2 {
			t.Fatal(setting)
		}
		for _, row := range setting.Impact.Results {
			if row.Collector == nil || len(row.Collector.Sites) != 1 {
				t.Fatal(row)
			}
			site := row.Collector.Sites[0]
			if site.Encoding != "proto" || site.EncodingLine != 7 || site.Compression != "none" || site.CompressionLine != 6 || len(row.Calls) > 0 {
				t.Fatal(row)
			}
		}
	}
	hit := one.Impact.Results[0]
	if hit.Operation != "POST /v1/logs" || hit.Collector == nil || len(hit.Collector.Sites) != 1 || hit.Collector.Sites[0].EndpointLine != 5 || len(hit.Calls) > 0 || len(hit.MatchedBy) != 1 || hit.MatchedBy[0] != "possible_otlp_export" {
		t.Fatal(hit)
	}
	if len(report.Results) != 2 {
		t.Fatal(report)
	}
	for _, row := range report.Results {
		if (row.Operation == "POST /v1/logs") != (row.Collector != nil) {
			t.Fatal(row)
		}
	}
}
