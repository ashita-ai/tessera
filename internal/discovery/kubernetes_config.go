package discovery

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Configuration is only considered in repository scans. Never query a
// cluster for it. References cannot cross directories or namespaces.
type configScope struct{ dir, namespace, name string }

type configEndpoints struct {
	seen    bool
	targets map[string]kubeID
}

func (r *repoKubernetes) config(dir, ns, name string) *configEndpoints {
	if name == "" {
		return nil
	}
	if r.configs == nil {
		r.configs = map[configScope]*configEndpoints{}
	}
	key := configScope{dir, ns, name}
	if r.configs[key] == nil {
		r.configs[key] = &configEndpoints{}
	}
	return r.configs[key]
}

var addressKey = regexp.MustCompile(`^([A-Z][A-Z0-9_]*_)?(ADDR|ADDRESS|HOST|HOSTNAME|ENDPOINT|URL)$`)

// Keep only a candidate service and namespace. Never retain raw configuration
// values, connection credentials, headers, paths or query parameters.
func configDestination(key, raw, ns string) kubeID {
	if !addressKey.MatchString(strings.ToUpper(key)) || strings.ContainsAny(raw, "@$?#{} \r\n\t") {
		return kubeID{}
	}
	if !strings.Contains(raw, "://") {
		raw = "//" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return kubeID{}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if strings.Contains(host, ".") {
		host, ns = kubeDNSParts(host)
	}
	if !IsValidKubernetesNamespace(host) || !IsValidKubernetesNamespace(ns) {
		return kubeID{}
	}
	return kubeID{namespace: ns, name: host}
}

func (r *repoKubernetes) readEndpoints(dir string, meta kubeMetadata, node *yaml.Node) {
	ns := meta.Namespace
	if ns == "" {
		ns = "default"
	}
	m := r.config(dir, ns, meta.Name)
	// A duplicate object leaves the effective configuration ambiguous.
	if m.seen {
		m.targets = nil
		return
	}
	m.seen = true
	var doc struct{ Data map[string]string }
	if node.Decode(&doc) != nil {
		return
	}
	m.targets = make(map[string]kubeID)
	for key, raw := range doc.Data {
		m.targets[key] = configDestination(key, raw, ns)
	}
}

type configSource struct {
	from *configEndpoints
	key  string
}

type containerConfig struct {
	env     map[string]configSource
	imports []configSource
}

// Unresolved imports, including Secret references, may shadow earlier
// entries. Explicit environment values take precedence over all envFrom.
func (c containerConfig) target(key string) (kubeID, bool) {
	if src, explicit := c.env[key]; explicit {
		if src.from == nil {
			return kubeID{}, true
		}
		return src.from.targets[src.key], true
	}
	for i := len(c.imports) - 1; i >= 0; i-- {
		src := c.imports[i]
		name, match := strings.CutPrefix(key, src.key)
		if !match {
			continue
		}
		if src.from == nil || src.from.targets == nil {
			return kubeID{}, true
		}
		if target, ok := src.from.targets[name]; ok {
			return target, true
		}
	}
	return kubeID{}, false
}

func (r *repoKubernetes) readConfigRefs(dir, ns string, rec *serviceRecord, node *yaml.Node) {
	var doc struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Env []struct {
							Name      string
							ValueFrom struct {
								Config struct{ Name, Key string } `yaml:"configMapKeyRef"`
							} `yaml:"valueFrom"`
						}
						EnvFrom []struct {
							Prefix string
							Config struct{ Name string } `yaml:"configMapRef"`
						} `yaml:"envFrom"`
					}
				}
			}
		}
	}
	if node.Decode(&doc) != nil {
		return
	}
	for _, c := range doc.Spec.Template.Spec.Containers {
		env := containerConfig{env: map[string]configSource{}}
		for _, ev := range c.Env {
			ref := ev.ValueFrom.Config
			env.env[ev.Name] = configSource{r.config(dir, ns, ref.Name), ref.Key}
		}
		for _, ev := range c.EnvFrom {
			env.imports = append(env.imports, configSource{r.config(dir, ns, ev.Config.Name), ev.Prefix})
		}
		if len(env.env)+len(env.imports) > 0 {
			rec.configs = append(rec.configs, env)
		}
	}
}

// Intersect actual source lookups with configuration imports. A workload
// importing a directory of service addresses rarely consumes all of them.
func (rec *serviceRecord) readConfiguredTargets(sig *codeSignals, services repoBindings, file, src string) {
	if len(services) == 0 || !strings.Contains(src, "env") && !strings.Contains(src, "@Value") {
		return
	}
	if strings.HasSuffix(file, "Test.java") || strings.HasSuffix(file, "Tests.java") {
		return
	}
	record := func(key string, line int) {
		if !addressKey.MatchString(key) {
			return
		}
		if _, explicit := rec.destinations[key]; explicit {
			return
		}
		var owner string
		matched := false
		for _, env := range rec.configs {
			endpoint, found := env.target(key)
			if !found {
				continue
			}
			matched = true
			// An unrendered base, a Secret override or a missing import
			// cannot supply evidence for this container. Other checked-in
			// deployments may independently establish the same dependency.
			if endpoint.name == "" {
				continue
			}
			name := services.service(endpoint.name, endpoint.namespace)
			if name == "" || owner != "" && name != owner {
				owner = ""
				break
			}
			owner = name
		}
		if !matched {
			return
		}
		if rec.destinations == nil {
			rec.destinations = map[string][]string{}
		}
		// Suppress generic key-name guesses for ambiguous or unresolved
		// settings. Never expose the ConfigMap name or its contents.
		rec.destinations[key] = nil
		if owner != "" && owner != rec.name {
			rec.destinations[key] = []string{owner}
			sig.calledEnvRef[key] = fmt.Sprintf("%s:%d", file, line)
		}
	}
	configReads(path.Ext(file), src, record)
}

func configReads(ext, src string, record func(string, int)) {
	read := func(tokens []jsToken) {
		for i, t := range tokens {
			if t.literal {
				continue
			}
			s := tokens[i:]
			matches := func(parts ...string) bool {
				if len(s) <= len(parts) {
					return false
				}
				for j, p := range parts {
					if s[j].literal || s[j].value != p {
						return false
					}
				}
				return true
			}
			literal := func(index int) bool {
				return len(s) > index+1 && s[index].literal && !s[index+1].literal &&
					(s[index+1].value == ")" || s[index+1].value == "]" || s[index+1].value == ",")
			}
			switch {
			case ext == ".py" && matches("os", ".", "environ", ".", "get", "(") && literal(6):
				record(s[6].value, t.line)
			case ext == ".py" && (matches("os", ".", "getenv", "(") || matches("os", ".", "environ", "[")) && literal(4):
				record(s[4].value, t.line)
			case ext == ".java" && matches("System", ".", "getenv", "(") && literal(4):
				record(s[4].value, t.line)
			case ext == ".java" && matches("@", "Value", "(") && literal(3):
				if _, expr, ok := strings.Cut(s[3].value, "${"); ok {
					if key, _, closed := strings.Cut(expr, "}"); closed {
						record(key, t.line)
					}
				}
			case ext == ".go" && (matches("os", ".", "Getenv", "(") || matches("os", ".", "LookupEnv", "(")) && literal(4):
				record(s[4].value, t.line)
			case (strings.HasPrefix(ext, ".js") || strings.HasPrefix(ext, ".ts") || ext == ".mjs" || ext == ".cjs") &&
				(matches("process", ".", "env", ".") && !s[4].literal || matches("process", ".", "env", "[") && literal(4)):
				record(s[4].value, t.line)
			}
		}
	}
	if ext == ".py" {
		pythonStatements(src, func(ts []jsToken, _ int) { read(ts) })
		return
	}
	tokens, _ := jsTokens(src)
	read(tokens)
}
