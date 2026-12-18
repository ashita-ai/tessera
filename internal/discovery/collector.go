package discovery

import (
	"bytes"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// CollectorExport locates a pipeline's reference to an OTLP/HTTP exporter
// and the endpoint setting it uses. Keep all endpoint values private.
// Neither a matching path nor a pipeline definition establishes deployment.
type CollectorExport struct {
	host         string
	File         string `json:"file"`
	PipelineLine int    `json:"pipeline_line"`
	EndpointLine int    `json:"endpoint_line"`
	RuntimeBase  bool   `json:"runtime_base,omitempty"`
}

type collectorConfig struct {
	Receivers map[string]yaml.Node            `yaml:"receivers"`
	Exporters map[string]map[string]yaml.Node `yaml:"exporters"`
	Service   struct {
		Pipelines map[string]struct {
			Receivers []string    `yaml:"receivers"`
			Exporters []yaml.Node `yaml:"exporters"`
		} `yaml:"pipelines"`
	} `yaml:"service"`
}

var collectorBase = regexp.MustCompile(`^\$\{env:[A-Za-z_][A-Za-z0-9_]*\}$`)

// Only the conventional signal paths are candidates. An explicit signal
// endpoint replaces the base entirely. A runtime override has no known path.
func collectorEndpoint(exporter map[string]yaml.Node, signal string) (yaml.Node, bool) {
	endpoint, override := exporter[signal+"_endpoint"]
	if !override {
		endpoint = exporter["endpoint"]
	}
	if endpoint.Kind != yaml.ScalarNode || endpoint.ShortTag() != "!!str" || endpoint.Value == "" {
		return yaml.Node{}, false
	}
	if !override && collectorBase.MatchString(endpoint.Value) {
		return endpoint, true
	}
	u, err := url.Parse(endpoint.Value)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return yaml.Node{}, false
	}
	if override && u.Path == "/v1/"+signal || !override && (u.Path == "" || u.Path == "/") {
		return endpoint, true
	}
	return yaml.Node{}, false
}

func (r *AutoDetectResult) readCollector(file string, data []byte) {
	if len(data) > 512<<10 || !bytes.Contains(data, []byte("otlp")) || !bytes.Contains(data, []byte("pipelines")) || !bytes.Contains(data, []byte("exporters")) {
		return
	}
	var cfg collectorConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if dec.Decode(&cfg) != nil || dec.Decode(new(yaml.Node)) != io.EOF {
		return
	}
	for _, id := range sortedKeys(cfg.Service.Pipelines) {
		signal, _, _ := strings.Cut(id, "/")
		if signal != "logs" && signal != "metrics" && signal != "traces" {
			continue
		}
		pipe := cfg.Service.Pipelines[id]
		if len(pipe.Receivers) == 0 || slices.ContainsFunc(pipe.Receivers, func(name string) bool { _, ok := cfg.Receivers[name]; return !ok }) {
			continue
		}
		for _, ref := range pipe.Exporters {
			kind, _, _ := strings.Cut(ref.Value, "/")
			if ref.Kind != yaml.ScalarNode || kind != "otlphttp" && kind != "otlp_http" {
				continue
			}
			target, ok := collectorEndpoint(cfg.Exporters[ref.Value], signal)
			if !ok {
				continue
			}
			op := "POST /v1/" + signal
			if r.CollectorExports == nil {
				r.CollectorExports = map[string][]CollectorExport{}
			}
			hint := CollectorExport{File: file, PipelineLine: ref.Line, EndpointLine: target.Line, RuntimeBase: collectorBase.MatchString(target.Value)}
			if !hint.RuntimeBase {
				u, _ := url.Parse(target.Value)
				hint.host = u.Hostname()
			}
			r.CollectorExports[op] = append(r.CollectorExports[op], hint)
		}
	}
}

// MayTarget rejects unrelated literal hosts. A runtime base is a lead
// only when the checkout has one matching registration.
func (e CollectorExport) MayTarget(service string, unique bool) bool {
	if e.RuntimeBase {
		return unique
	}
	return e.host != "" && strings.EqualFold(service, e.host)
}
