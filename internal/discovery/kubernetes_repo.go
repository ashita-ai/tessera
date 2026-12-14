package discovery

import (
	"bytes"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
)

// A checkout may contain a release, deployment examples and independent
// overlays. Match selectors within one directory and namespace. Only promote
// an alias to repository scope when every definition agrees on its target.
type repoKubernetes struct {
	pods     map[string]kubeLabelIndex
	services map[string][]repoService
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
	for {
		var doc kubeObject
		if err := dec.Decode(&doc); err != nil {
			return
		}
		if doc.APIVersion == "" || !kubeKind(doc.Kind) {
			continue
		}
		name := strings.TrimSpace(doc.Metadata.Name)
		if name == "" {
			name = strings.TrimSpace(doc.Metadata.Labels["app.kubernetes.io/name"])
		}
		if name == "" {
			name = strings.TrimSpace(doc.Metadata.Labels["app"])
		}
		if name == "" {
			continue
		}
		ns := doc.Metadata.Namespace
		if ns == "" {
			ns = "default"
		}
		if doc.Kind == "Service" {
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
		for _, c := range append(pod.Spec.Containers, pod.Spec.InitContainers...) {
			for _, ev := range c.Env {
				if ev.Value != "" {
					rec.envVars = append(rec.envVars, envEntry{key: ev.Name, value: ev.Value, src: "kubernetes:env", namespace: ns})
				}
			}
		}
	}
}

func (r *repoKubernetes) resolve(svcs map[string]*serviceRecord, deps []domain.InferredDepInfo, register registerService) {
	declared := map[string]bool{}
	for _, d := range deps {
		declared[d.Producer] = true
	}
	for _, name := range sortedKeys(r.services) {
		defs := r.services[name]
		id := kubeID{defs[0].namespace, name}
		target := ""
		if svcs[name] == nil && !declared[name] {
			for _, def := range defs {
				w, _ := r.pods[def.dir].resolve(id, def.selector)
				if w == nil || def.namespace != id.namespace || (target != "" && target != w.node.Name) {
					target = ""
					break
				}
				target = w.node.Name
			}
		}
		if target == "" {
			rec := register(name, defs[0].root, "kubernetes", domain.NodeService)
			for _, def := range defs {
				rec.recordNamespace(def.namespace)
			}
			continue
		}
		rec := svcs[target]
		if rec.aliases == nil {
			rec.aliases = map[string]string{}
		}
		rec.aliases[name] = id.namespace
	}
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
	return hosts
}

func serviceHost(host, namespace string, hosts map[string]*serviceRecord) *serviceRecord {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	name := host
	if hosts[host] == nil {
		name, namespace = kubeDNSParts(host)
	}
	rec := hosts[name]
	if rec != nil && !rec.matchesNamespace(name, namespace) {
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

// Only a qualified Service DNS name can stand in for its short name.
// A public hostname with the same first component is unrelated.
func kubeDNSParts(host string) (name, namespace string) {
	parts := strings.SplitN(host, ".", 4)
	if len(parts) < 3 || parts[2] != "svc" || parts[1] == "" {
		return "", ""
	}
	return parts[0], parts[1]
}
