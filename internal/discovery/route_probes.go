package discovery

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// ProbeReference identifies a literal HTTP probe path in the current tree.
// Chart references have no resolved workload. The template might never render.
type ProbeReference struct {
	Kind      string `json:"kind"`
	Location  string `json:"location"`
	Workload  string `json:"workload,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Chart     string `json:"chart,omitempty"`
}

type probeIndex map[calledOperation][]ProbeReference

// MissingFromFS compares registrations and checks whether current deployment
// files still refer to a removed path. Never promote probes to service calls.
func (base *RouteIndex) MissingFromFS(project string, tree fs.FS) ([]RouteRemoval, error) {
	removed, _, err := base.CompareRoutesFS(project, tree)
	return removed, err
}

// CompareRoutesFS returns the candidate evidence used for the comparison
// so operation watches can validate both revisions without rescanning.
func (base *RouteIndex) CompareRoutesFS(project string, tree fs.FS) ([]RouteRemoval, *AutoDetectResult, error) {
	probes := probeIndex{}
	for _, r := range base.routes {
		if strings.HasPrefix(r.Route, "GET /") && !strings.ContainsAny(r.Route, "{}*") {
			probes[calledOperation{r.ServiceName, r.Route}] = nil
		}
	}
	current, err := AutoDetectFS(project, tree, AutoDetectOptions{reviewProbes: probes})
	if err != nil {
		return nil, nil, err
	}
	removed := base.MissingFrom(current)
	for i, r := range removed {
		refs := probes[calledOperation{r.ServiceName, r.Route}]
		slices.SortStableFunc(refs, func(a, b ProbeReference) int {
			return strings.Compare(a.Location, b.Location)
		})
		removed[i].Probes = slices.Compact(refs)
	}
	return removed, current, nil
}

// Limit the decoded fields to the probe target. Paths are used for matching
// only. In particular never copy headers, arguments or query strings to JSON.
type probeTarget struct {
	HTTPGet struct {
		Host string
		Path yaml.Node
	} `yaml:"httpGet"`
}

type probeWorkload struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string
	Metadata   struct{ Name, Namespace string }
	Spec       struct {
		Template struct {
			Spec struct {
				Containers []struct {
					Startup   probeTarget `yaml:"startupProbe"`
					Liveness  probeTarget `yaml:"livenessProbe"`
					Readiness probeTarget `yaml:"readinessProbe"`
				}
			}
		}
	}
}

func (idx probeIndex) add(name, file string, lineOffset int, probe probeTarget, ref ProbeReference) {
	p := probe.HTTPGet.Path
	if probe.HTTPGet.Host != "" || p.Kind != yaml.ScalarNode || !strings.HasPrefix(p.Value, "/") || strings.ContainsAny(p.Value, "{}$?#") {
		return
	}
	key := calledOperation{name, "GET " + normalizeRoutePath(p.Value)}
	if _, ok := idx[key]; !ok {
		return
	}
	ref.Location = fmt.Sprintf("%s:%d", file, lineOffset+p.Line)
	idx[key] = append(idx[key], ref)
}

func (idx probeIndex) read(tree fs.FS, file, content string) {
	if strings.Contains(content, "{{") {
		if dir, _, ok := strings.Cut("/"+file, "/templates/"); ok {
			var chart struct{ Name string }
			raw, found := readCandidate(tree, path.Join(strings.TrimPrefix(dir, "/"), "Chart.yaml"), 128<<10)
			if found && yaml.Unmarshal(raw, &chart) == nil && chart.Name != "" {
				idx.readChart(chart.Name, file, content)
				return
			}
		}
	}
	dec := yaml.NewDecoder(strings.NewReader(content))
	for {
		var w probeWorkload
		if dec.Decode(&w) != nil {
			return
		}
		if w.APIVersion != "apps/v1" || !kubeKind(w.Kind) || w.Kind == "Service" || w.Metadata.Name == "" ||
			w.Metadata.Namespace != "" && !IsValidKubernetesNamespace(w.Metadata.Namespace) {
			continue
		}
		for _, c := range w.Spec.Template.Spec.Containers {
			add := func(kind string, p probeTarget) {
				idx.add(w.Metadata.Name, file, 0, p, ProbeReference{Kind: kind, Workload: w.Kind + "/" + w.Metadata.Name, Namespace: w.Metadata.Namespace})
			}
			add("startupProbe", c.Startup)
			add("livenessProbe", c.Liveness)
			add("readinessProbe", c.Readiness)
		}
	}
}

// Read only self-contained literal probe blocks. Do not evaluate Helm
// functions, load values, or assume which conditional branch will render.
func (idx probeIndex) readChart(name, file, content string) {
	lines := strings.Split(content, "\n")
	for i := 0; i < len(lines); i++ {
		key, _, _ := strings.Cut(lines[i], "#")
		switch strings.TrimSpace(key) {
		case "startupProbe:", "livenessProbe:", "readinessProbe:":
		default:
			continue
		}
		kind := strings.TrimSuffix(strings.TrimSpace(key), ":")
		start := i + 1
		indent := len(key) - len(strings.TrimLeft(key, " "))
		for i+1 < len(lines) {
			next := lines[i+1]
			if strings.TrimSpace(next) != "" && len(next)-len(strings.TrimLeft(next, " ")) <= indent {
				break
			}
			i++
		}
		var target probeTarget
		if i >= start && yaml.Unmarshal([]byte(strings.Join(lines[start:i+1], "\n")), &target) == nil {
			idx.add(name, file, start, target, ProbeReference{Kind: kind, Chart: name})
		}
	}
}
