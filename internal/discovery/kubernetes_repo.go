package discovery

import (
	"bytes"
	"io/fs"
	"path"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
)

// A checkout may contain a release, deployment examples and independent
// overlays. Match selectors within one directory and namespace. Only promote
// an alias to repository scope when every definition agrees on its target.
type repoIngressRoute struct {
	namespace string
	host      string
	basePath  string
	service   string
}

type repoKubernetes struct {
	configs   map[configScope]*configEndpoints
	pods      map[string]kubeLabelIndex
	services  map[string][]repoService
	ingresses []repoIngressRoute
	patches   map[string]map[string]bool
}

// A fixture can share a workload name with the actual deployment and
// contribute spurious env, selectors and probes. Do keep deploy/test and
// other ordinary environment names. Paths are relative to the scan root.
func (r *repoKubernetes) skipManifest(root fs.FS, rel, content string) bool {
	dir := path.Dir(rel)
	for part := range strings.SplitSeq(dir, "/") {
		switch strings.ToLower(part) {
		case "testdata", "__tests__", "fixtures":
			return true
		}
	}
	if !strings.Contains(content, "apiVersion") {
		return false
	}
	if r.patches == nil {
		r.patches = map[string]map[string]bool{}
	}
	if _, seen := r.patches[dir]; !seen {
		r.patches[dir] = kustomizePatches(root, dir)
	}
	return r.patches[dir][path.Base(rel)]
}

// A Kustomize patch can look exactly like a standalone resource, but its
// metadata.name can be ignored in favor of the target selector. Only
// exclude explicit sibling patches. Never open paths supplied by the file.
func kustomizePatches(root fs.FS, dir string) map[string]bool {
	entries, _ := fs.ReadDir(root, dir)
	for _, entry := range entries {
		switch entry.Name() {
		case "kustomization.yaml", "kustomization.yml", "Kustomization":
		default:
			continue
		}
		if !entry.Type().IsRegular() {
			continue
		}
		raw, ok := readCandidate(root, path.Join(dir, entry.Name()), 256<<10)
		var cfg struct {
			Version   string `yaml:"apiVersion"`
			Kind      string
			Resources []string
			Patches   []struct{ Path string }
			Strategic []string `yaml:"patchesStrategicMerge"`
		}
		if !ok || yaml.Unmarshal(raw, &cfg) != nil || !strings.HasPrefix(cfg.Version, "kustomize.config.k8s.io/") ||
			(cfg.Kind != "Kustomization" && cfg.Kind != "Component") {
			continue
		}
		patches := map[string]bool{}
		for _, p := range cfg.Patches {
			patches[path.Clean(p.Path)] = true
		}
		for _, p := range cfg.Strategic {
			patches[path.Clean(p)] = true
		}
		for _, p := range cfg.Resources {
			delete(patches, path.Clean(p))
		}
		return patches
	}
	return nil
}

type repoService struct {
	dir, root, namespace string
	selector             map[string]any
}

type registerService func(name, rootPath, source string, kind domain.NodeKind) *serviceRecord

func (r *repoKubernetes) read(data []byte, dir string, register registerService) {
	dir = normalizeRelPath(dir)
	root := dir
	if strings.HasPrefix(dir, "k8s") || strings.HasPrefix(dir, "deploy") || strings.HasPrefix(dir, "manifests") {
		root = ""
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	hasRefs := bytes.Contains(data, []byte("configMapRef")) || bytes.Contains(data, []byte("configMapKeyRef"))
	for {
		var node yaml.Node
		if err := dec.Decode(&node); err != nil {
			return
		}
		var doc kubeObject
		if err := node.Decode(&doc); err != nil {
			return
		}
		if doc.Metadata.Namespace != "" && !IsValidKubernetesNamespace(doc.Metadata.Namespace) {
			continue
		}
		if doc.Kind == "ConfigMap" && doc.APIVersion == "v1" && doc.Metadata.Name != "" {
			if len(doc.Metadata.Name) <= 253 && snapshotSubdomain.MatchString(doc.Metadata.Name) {
				r.readEndpoints(dir, doc.Metadata, &node)
			}
			continue
		}
		if doc.Kind == "Ingress" && doc.APIVersion != "" {
			r.readIngress(doc.Metadata.Namespace, &node)
			continue
		}
		if doc.APIVersion == "" || !kubeKind(doc.Kind) {
			continue
		}
		name := doc.Metadata.Name
		if name == "" {
			name = strings.TrimSpace(doc.Metadata.Labels["app.kubernetes.io/name"])
		}
		if name == "" {
			name = strings.TrimSpace(doc.Metadata.Labels["app"])
		}
		// Unrendered placeholders are common in chart overlays. Services
		// require a single DNS label, while workloads permit subdomains.
		if len(name) > 253 || !snapshotSubdomain.MatchString(name) {
			continue
		}
		ns := doc.Metadata.Namespace
		if ns == "" {
			ns = "default"
		}
		if doc.Kind == "Service" {
			if doc.APIVersion == "v1" && !IsValidKubernetesNamespace(name) {
				continue
			}
			if r.services == nil {
				r.services = map[string][]repoService{}
			}
			r.services[name] = append(r.services[name], repoService{dir, root, ns, doc.Spec.Selector})
			continue
		}
		pod := doc.Spec.Template
		if len(pod.Metadata.Labels) > 0 {
			if r.pods == nil {
				r.pods = map[string]kubeLabelIndex{}
			}
			if r.pods[dir] == nil {
				r.pods[dir] = kubeLabelIndex{}
			}
			r.pods[dir].add(&kubeWorkload{node: domain.InfraNode{Name: name, Namespace: ns}, labels: pod.Metadata.Labels})
		}
		kind := domain.NodeService
		for _, c := range pod.Spec.Containers {
			if k, skip := classifyImageKind(c.Image); !skip && k != domain.NodeService {
				kind = k
				break
			}
		}
		rec := register(name, root, "kubernetes", kind)
		if rec == nil {
			continue
		}
		rec.recordNamespace(ns)
		if hasRefs {
			r.readConfigRefs(dir, ns, rec, &node)
		}
		for _, c := range append(pod.Spec.Containers, pod.Spec.InitContainers...) {
			for _, ev := range c.Env {
				if ev.Value != "" {
					rec.envVars = append(rec.envVars, envEntry{key: ev.Name, value: ev.Value, src: "kubernetes:env", namespace: ns})
				}
			}
		}
	}
}

type repoBindings map[domain.KubernetesResource]string

func (r *repoKubernetes) resolve(svcs map[string]*serviceRecord, deps []domain.InferredDepInfo, register registerService) repoBindings {
	bindings := make(repoBindings)
	declared := map[string]bool{}
	for _, d := range deps {
		declared[d.Producer] = true
	}
	for _, name := range sortedKeys(r.services) {
		defs := r.services[name]
		// Resolve each namespace independently. Conflicting overlays within
		// one namespace cannot identify a single backing workload.
		byNS := map[string]string{}
		for _, def := range defs {
			id := kubeID{def.namespace, name}
			w, _ := r.pods[def.dir].resolve(id, def.selector)
			prior, seen := byNS[def.namespace]
			if w == nil || seen && prior != w.node.Name {
				byNS[def.namespace] = ""
			} else {
				byNS[def.namespace] = w.node.Name
			}
		}
		// An existing project keeps its name and source ownership even
		// when the Service of that name selects a replacement workload.
		existing := svcs[name]
		hasWorkload := existing != nil && len(existing.kubeNamespaces) != 0
		alias := len(byNS) == 1 && existing == nil && !declared[name]
		for ns, target := range byNS {
			if alias && target != "" {
				rec := svcs[target]
				if rec.aliases == nil {
					rec.aliases = map[string]string{}
				}
				rec.aliases[name] = ns
			} else {
				rec := register(name, defs[0].root, "kubernetes", domain.NodeService)
				if target == "" {
					target = name
				}
				if !hasWorkload || target == name {
					rec.recordNamespace(ns)
				}
			}
			bindings[domain.KubernetesResource{Kind: "Service", Namespace: ns, Name: name}] = target
		}
	}
	for _, ing := range r.ingresses {
		target := bindings.service(ing.service, ing.namespace)
		if target == "" {
			if svcs[ing.service] != nil {
				target = ing.service
			}
		}
		rec := svcs[target]
		if rec == nil {
			continue
		}
		if ing.host != "" {
			if rec.declaredHosts == nil {
				rec.declaredHosts = map[string]bool{}
			}
			rec.declaredHosts[ing.host] = true
		}
		if ing.basePath != "" && !containsString(rec.declaredBasePaths, ing.basePath) {
			rec.declaredBasePaths = append(rec.declaredBasePaths, ing.basePath)
		}
		rec.declaredEndpoints = append(rec.declaredEndpoints, DiscoveredEndpoint{
			ServiceName: rec.name,
			Host:        ing.host,
			BasePath:    ing.basePath,
			Source:      "kubernetes",
		})
	}
	return bindings
}

func (r *repoKubernetes) readIngress(ns string, node *yaml.Node) {
	if ns == "" {
		ns = "default"
	}
	var ing struct {
		Spec struct {
			Rules []struct {
				Host string `yaml:"host"`
				HTTP struct {
					Paths []struct {
						Path    string `yaml:"path"`
						Backend struct {
							Service struct {
								Name string `yaml:"name"`
							} `yaml:"service"`
							ServiceName string `yaml:"serviceName"`
						} `yaml:"backend"`
					} `yaml:"paths"`
				} `yaml:"http"`
			} `yaml:"rules"`
		} `yaml:"spec"`
	}
	if err := node.Decode(&ing); err != nil {
		return
	}
	for _, rule := range ing.Spec.Rules {
		host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rule.Host), "."))
		if host == "" || host == "localhost" || host == "127.0.0.1" || strings.ContainsAny(host, "*?{} \t\r\n") {
			continue
		}
		for _, p := range rule.HTTP.Paths {
			svcName := strings.TrimSpace(p.Backend.Service.Name)
			if svcName == "" {
				svcName = strings.TrimSpace(p.Backend.ServiceName)
			}
			if svcName == "" {
				continue
			}
			bp := cleanServerBasePath(p.Path)
			r.ingresses = append(r.ingresses, repoIngressRoute{
				namespace: ns,
				host:      host,
				basePath:  bp,
				service:   svcName,
			})
		}
	}
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func (b repoBindings) service(name, namespace string) string {
	return b[domain.KubernetesResource{Kind: "Service", Namespace: namespace, Name: name}]
}

// A qualified hostname or a caller deployed in a known namespace can use
// the exact Service selector. If deployments disagree, suppress the guess.
func (b repoBindings) forCaller(host string, caller *serviceRecord) (target string, resolved bool) {
	if len(b) == 0 || host == "" {
		return "", false
	}
	host = strings.TrimSuffix(host, ".")
	if strings.Contains(host, ".") {
		name, ns := kubeDNSParts(host)
		target = b.service(name, ns)
		return target, target != ""
	}
	if caller == nil {
		return "", false
	}
	seen := false
	for ns := range caller.kubeNamespaces {
		name := b.service(host, ns)
		if seen && name != target {
			return "", true
		}
		seen, target = true, name
	}
	return target, target != ""
}

// Keep DNS aliases out of service ownership and contract assignment.
func indexServiceHosts(svcs map[string]*serviceRecord) map[string]*serviceRecord {
	hosts := make(map[string]*serviceRecord, len(svcs))
	for name, rec := range svcs {
		hosts[name] = rec
		for alias := range rec.aliases {
			if svcs[alias] == nil {
				hosts[alias] = rec
			}
		}
	}
	declaredOwners := map[string]*serviceRecord{}
	ambiguous := map[string]bool{}
	for _, name := range sortedKeys(svcs) {
		rec := svcs[name]
		for host := range rec.declaredHosts {
			if hosts[host] != nil {
				continue
			}
			if prev, ok := declaredOwners[host]; ok && prev != rec {
				ambiguous[host] = true
				continue
			}
			declaredOwners[host] = rec
		}
	}
	for host, rec := range declaredOwners {
		if !ambiguous[host] {
			hosts[host] = rec
		}
	}
	return hosts
}

func serviceHost(host, namespace string, hosts map[string]*serviceRecord) *serviceRecord {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if rec := hosts[host]; rec != nil {
		if rec.matchesNamespace(host, namespace) {
			return rec
		}
		return nil
	}
	name, ns := kubeDNSParts(host)
	rec := hosts[name]
	if rec == nil || !rec.matchesQualifiedHost(host, name, ns) {
		return nil
	}
	return rec
}

func (rec *serviceRecord) recordNamespace(ns string) {
	if rec.kubeNamespaces == nil {
		rec.kubeNamespaces = map[string]bool{}
	}
	rec.kubeNamespaces[ns] = true
}

func (rec *serviceRecord) matchesNamespace(name, ns string) bool {
	if ns == "" {
		return true
	}
	if aliasNS := rec.aliases[name]; aliasNS != "" {
		return aliasNS == ns
	}
	return len(rec.kubeNamespaces) == 0 || rec.kubeNamespaces[ns]
}

// A short name is local to the caller's namespace. If a checkout deploys
// the same code in several namespaces, only infer a common destination.
func (rec *serviceRecord) matchesCallerNamespace(host string, caller *serviceRecord) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if caller == nil || strings.Contains(host, ".") {
		return true
	}
	for ns := range caller.kubeNamespaces {
		if !rec.matchesNamespace(host, ns) {
			return false
		}
	}
	return true
}

// A two-label address could also be a public domain. Require evidence
// for that exact namespace, even if a plain service name would match.
func (rec *serviceRecord) matchesQualifiedHost(host, name, namespace string) bool {
	if strings.Count(host, ".") == 1 {
		return rec.aliases[name] == namespace || name == strings.ToLower(rec.name) && rec.kubeNamespaces[namespace]
	}
	return rec.matchesNamespace(name, namespace)
}

// Accept the conventional Kubernetes search suffixes only. A public host
// such as api.shop.svc.example.com cannot stand in for api.shop.svc.
func kubeDNSParts(host string) (name, namespace string) {
	name, rest, _ := strings.Cut(host, ".")
	namespace, suffix, qualified := strings.Cut(rest, ".")
	if name == "" || namespace == "" || qualified && suffix != "svc" && suffix != "svc.cluster.local" {
		return "", ""
	}
	return name, namespace
}
