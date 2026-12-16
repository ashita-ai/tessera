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

type repoKubeArgRef struct {
	consumer string
	target   kubeID
}

type repoKubeConfigMount struct {
	consumer   string
	dir        string
	namespace  string
	configName string
}

type repoKubernetes struct {
	configs          map[configScope]*configEndpoints
	pods             map[string]kubeLabelIndex
	services         map[string][]repoService
	ingresses        []repoIngressRoute
	httpRoutes       []kubeHTTPRoute
	securityPolicies []kubeSecurityPolicy
	webhooks         []kubeWebhookEndpoint
	apiServices      []kubeAPIService
	argRefs          []repoKubeArgRef
	mountedConfigs   []repoKubeConfigMount
	patches          map[string]map[string]bool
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
		content := yamlContentNode(&node)
		if content == nil || content.Kind != yaml.MappingNode {
			continue
		}
		var doc kubeObject
		if err := node.Decode(&doc); err != nil {
			continue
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
		if doc.Kind == "HTTPRoute" && strings.HasPrefix(doc.APIVersion, "gateway.networking.k8s.io/") {
			if route := parseKubeHTTPRoute("default", &node); route != nil {
				r.httpRoutes = append(r.httpRoutes, *route)
			}
			continue
		}
		if doc.Kind == "SecurityPolicy" && strings.HasPrefix(doc.APIVersion, "gateway.envoyproxy.io/") {
			if sp := parseKubeSecurityPolicy("default", &node); sp != nil {
				r.securityPolicies = append(r.securityPolicies, *sp)
			}
			continue
		}
		if doc.Kind == "MutatingWebhookConfiguration" || doc.Kind == "ValidatingWebhookConfiguration" {
			r.webhooks = append(r.webhooks, parseKubeAdmissionWebhook(&node)...)
			continue
		}
		if doc.Kind == "APIService" && strings.HasPrefix(doc.APIVersion, "apiregistration.k8s.io/") {
			if apiSvc := parseKubeAPIService(&node); apiSvc != nil {
				r.apiServices = append(r.apiServices, *apiSvc)
			}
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
		primaryImage := ""
		for _, c := range pod.Spec.Containers {
			if primaryImage == "" && c.Image != "" {
				primaryImage = c.Image
			}
			if k := classifyKubeImageKind(c.Image); k != domain.NodeService {
				kind = k
				break
			}
		}
		rec := register(name, root, "kubernetes", kind)
		if rec == nil {
			continue
		}
		if rec.image == "" && primaryImage != "" {
			rec.image = primaryImage
		}
		if dir != "" {
			rec.kubeManifestDirs = append(rec.kubeManifestDirs, dir)
		}
		rec.recordNamespace(ns)
		if hasRefs {
			r.readConfigRefs(dir, ns, rec, &node)
		}
		for _, c := range append(pod.Spec.Containers, pod.Spec.InitContainers...) {
			if len(c.Command) > 0 {
				rec.kubeArgs = append(rec.kubeArgs, c.Command...)
			}
			if len(c.Args) > 0 {
				rec.kubeArgs = append(rec.kubeArgs, c.Args...)
			}
			for _, target := range extractKubeArgTargets(append(append([]string{}, c.Command...), c.Args...), ns) {
				r.argRefs = append(r.argRefs, repoKubeArgRef{consumer: name, target: target})
			}
			for _, ev := range c.Env {
				if ev.Value != "" {
					rec.envVars = append(rec.envVars, envEntry{key: ev.Name, value: ev.Value, src: "kubernetes:env", namespace: ns})
				}
			}
		}
		for _, vol := range pod.Spec.Volumes {
			if vol.ConfigMap != nil && strings.TrimSpace(vol.ConfigMap.Name) != "" {
				r.mountedConfigs = append(r.mountedConfigs, repoKubeConfigMount{
					consumer:   name,
					dir:        dir,
					namespace:  ns,
					configName: strings.TrimSpace(vol.ConfigMap.Name),
				})
			}
		}
	}
}

type repoBindings map[domain.KubernetesResource]string

func (r *repoKubernetes) resolve(svcs map[string]*serviceRecord, deps []domain.InferredDepInfo, register registerService) (repoBindings, []domain.InferredDepInfo) {
	bindings := make(repoBindings)
	var extraDeps []domain.InferredDepInfo
	declared := map[string]bool{}
	for _, d := range deps {
		declared[d.Producer] = true
	}
	resolveCrossDir := func(id kubeID, selector map[string]any) *kubeWorkload {
		var matched *kubeWorkload
		for _, dir := range sortedKeys(r.pods) {
			w, ambiguous := r.pods[dir].resolve(id, selector)
			if ambiguous {
				return nil
			}
			if w != nil {
				if matched != nil && matched.node.Name != w.node.Name {
					return nil
				}
				matched = w
			}
		}
		return matched
	}
	for _, name := range sortedKeys(r.services) {
		defs := r.services[name]
		// Resolve each namespace independently. Conflicting overlays within
		// one namespace cannot identify a single backing workload.
		byNS := map[string]string{}
		for _, def := range defs {
			id := kubeID{def.namespace, name}
			w, _ := r.pods[def.dir].resolve(id, def.selector)
			// If a single Service definition lives in a directory with no workloads
			// (e.g. k8s/services/ separate from k8s/deployments/), match uniquely in-namespace.
			if w == nil && len(defs) == 1 && len(r.pods[def.dir]) == 0 {
				w = resolveCrossDir(id, def.selector)
			}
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

	reconcileKubeNestedModules(svcs, bindings, deps)

	resolveTarget := func(id kubeID) *serviceRecord {
		if target := bindings.service(id.name, id.namespace); target != "" && svcs[target] != nil {
			return svcs[target]
		}
		if rec := svcs[id.name]; rec != nil && rec.matchesNamespace(id.name, id.namespace) {
			return rec
		}
		return nil
	}

	for _, ing := range r.ingresses {
		rec := resolveTarget(kubeID{namespace: ing.namespace, name: ing.service})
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

	// Gateway API HTTPRoutes
	routeBackends := map[kubeID][]string{}
	gatewayBackends := map[kubeID][]string{}
	for _, route := range r.httpRoutes {
		rid := kubeID{namespace: route.namespace, name: route.name}
		for _, b := range route.backends {
			rec := resolveTarget(b.service)
			if rec == nil {
				continue
			}
			if !containsString(routeBackends[rid], rec.name) {
				routeBackends[rid] = append(routeBackends[rid], rec.name)
			}
			for _, pref := range route.parentRefs {
				if pref.kind == "Gateway" {
					gid := kubeID{namespace: pref.namespace, name: pref.name}
					if !containsString(gatewayBackends[gid], rec.name) {
						gatewayBackends[gid] = append(gatewayBackends[gid], rec.name)
					}
					if gw := resolveTarget(gid); gw != nil && gw.name != rec.name {
						extraDeps = append(extraDeps, domain.InferredDepInfo{
							Consumer: gw.name, Producer: rec.name, OperationKey: "*",
							Source: "kubernetes:gateway", Evidence: "HTTPRoute",
						})
					}
				}
			}
			hosts := route.hostnames
			if len(hosts) == 0 && b.basePath != "" {
				hosts = []string{""}
			}
			for _, host := range hosts {
				if host != "" {
					if rec.declaredHosts == nil {
						rec.declaredHosts = map[string]bool{}
					}
					rec.declaredHosts[host] = true
				}
				if b.basePath != "" && !containsString(rec.declaredBasePaths, b.basePath) {
					rec.declaredBasePaths = append(rec.declaredBasePaths, b.basePath)
				}
				rec.declaredEndpoints = append(rec.declaredEndpoints, DiscoveredEndpoint{
					ServiceName: rec.name,
					Host:        host,
					BasePath:    b.basePath,
					Source:      "kubernetes",
				})
			}
		}
	}

	// Envoy SecurityPolicies (extAuth)
	for _, sp := range r.securityPolicies {
		var authServices []string
		for _, authID := range sp.authBackends {
			if rec := resolveTarget(authID); rec != nil && !containsString(authServices, rec.name) {
				authServices = append(authServices, rec.name)
			}
		}
		if len(authServices) == 0 {
			continue
		}
		for _, tr := range sp.targetRefs {
			tid := kubeID{namespace: tr.namespace, name: tr.name}
			switch tr.kind {
			case "HTTPRoute":
				for _, backend := range routeBackends[tid] {
					for _, auth := range authServices {
						if backend != auth {
							extraDeps = append(extraDeps, domain.InferredDepInfo{
								Consumer: backend, Producer: auth, OperationKey: "*",
								Source: "kubernetes:security-policy", Evidence: "SecurityPolicy extAuth",
							})
						}
					}
				}
			case "Gateway":
				if gw := resolveTarget(tid); gw != nil {
					for _, auth := range authServices {
						if gw.name != auth {
							extraDeps = append(extraDeps, domain.InferredDepInfo{
								Consumer: gw.name, Producer: auth, OperationKey: "*",
								Source: "kubernetes:security-policy", Evidence: "SecurityPolicy extAuth",
							})
						}
					}
				} else {
					for _, backend := range gatewayBackends[tid] {
						for _, auth := range authServices {
							if backend != auth {
								extraDeps = append(extraDeps, domain.InferredDepInfo{
									Consumer: backend, Producer: auth, OperationKey: "*",
									Source: "kubernetes:security-policy", Evidence: "SecurityPolicy extAuth",
								})
							}
						}
					}
				}
			}
		}
	}

	// Admission Webhooks (MutatingWebhookConfiguration / ValidatingWebhookConfiguration)
	for _, wh := range r.webhooks {
		if rec := resolveTarget(wh.service); rec != nil {
			route := "POST " + wh.path
			if !containsString(rec.kubeRoutes, route) {
				rec.kubeRoutes = append(rec.kubeRoutes, route)
			}
		}
	}

	// APIService (apiregistration.k8s.io)
	for _, apiSvc := range r.apiServices {
		if rec := resolveTarget(apiSvc.service); rec != nil {
			basePath := ""
			if apiSvc.group != "" && apiSvc.version != "" {
				basePath = cleanServerBasePath("/apis/" + apiSvc.group + "/" + apiSvc.version)
			}
			if basePath != "" {
				if !containsString(rec.declaredBasePaths, basePath) {
					rec.declaredBasePaths = append(rec.declaredBasePaths, basePath)
				}
				rec.declaredEndpoints = append(rec.declaredEndpoints, DiscoveredEndpoint{
					ServiceName: rec.name,
					BasePath:    basePath,
					Source:      "kubernetes",
				})
			}
		}
	}

	// Container args & command service references
	for _, ref := range r.argRefs {
		if target := resolveTarget(ref.target); target != nil && target.name != ref.consumer {
			extraDeps = append(extraDeps, domain.InferredDepInfo{
				Consumer: ref.consumer, Producer: target.name, OperationKey: "*",
				Source: "kubernetes:args", Evidence: "container args",
			})
		}
	}

	// Mounted ConfigMap volume references
	for _, mount := range r.mountedConfigs {
		cm := r.configs[configScope{mount.dir, mount.namespace, mount.configName}]
		if cm == nil {
			// Fallback when ConfigMap lives in a sibling manifest directory within the same namespace
			var unique *configEndpoints
			ambiguous := false
			for scope, candidate := range r.configs {
				if scope.namespace == mount.namespace && scope.name == mount.configName {
					if unique != nil {
						ambiguous = true
						break
					}
					unique = candidate
				}
			}
			if !ambiguous {
				cm = unique
			}
		}
		if cm == nil || len(cm.volumeTargets) == 0 {
			continue
		}
		for _, targetID := range cm.volumeTargets {
			if target := resolveTarget(targetID); target != nil && target.name != mount.consumer {
				extraDeps = append(extraDeps, domain.InferredDepInfo{
					Consumer: mount.consumer, Producer: target.name, OperationKey: "*",
					Source: "kubernetes:configmap", Evidence: "mounted configmap",
				})
			}
		}
	}

	// Standard OTLP endpoint env vars configured via ConfigMap (configMapKeyRef / envFrom).
	// OTel SDKs consume these variables implicitly without user-code os.Getenv calls.
	for _, svcName := range sortedKeys(svcs) {
		rec := svcs[svcName]
		if rec == nil || len(rec.configs) == 0 {
			continue
		}
		for _, key := range otlpEndpointEnvKeys {
			var owner string
			matched := false
			for _, envCfg := range rec.configs {
				endpoint, found := envCfg.target(key)
				if !found {
					continue
				}
				matched = true
				if endpoint.name == "" {
					continue
				}
				target := resolveTarget(endpoint.kubeID)
				if target == nil || (owner != "" && owner != target.name) {
					owner = ""
					break
				}
				owner = target.name
			}
			if matched && owner != "" && owner != rec.name {
				extraDeps = append(extraDeps, domain.InferredDepInfo{
					Consumer: rec.name, Producer: owner, OperationKey: "*",
					Source: "kubernetes:configmap", Evidence: "env:" + key,
				})
			}
		}
	}

	return bindings, extraDeps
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

func isKubeManifestRoot(rootPath string) bool {
	if rootPath == "" {
		return true
	}
	for part := range strings.SplitSeq(rootPath, "/") {
		switch strings.ToLower(part) {
		case "k8s", "kubernetes", "deploy", "deployment", "deployments", "manifests", "charts", "helm", "infra", "overlays", "base":
			return true
		}
	}
	return false
}

func matchesKubeNestedModuleName(kubeName, codeName, codeRoot string) bool {
	parts := strings.Split(normalizeRelPath(codeRoot), "/")
	if len(parts) < 2 {
		return false
	}
	sub := parts[len(parts)-1]
	parent := parts[len(parts)-2]
	if sub == "" || parent == "" || !strings.EqualFold(sub, codeName) {
		return false
	}
	if strings.EqualFold(kubeName, parent+"-"+sub) {
		return true
	}
	if len(parts) > 2 && strings.EqualFold(kubeName, strings.Join(parts, "-")) {
		return true
	}
	return false
}

// reconcileKubeNestedModules merges a code-discovered nested module named
// `<subservice>` at `<parent>/<subservice>` with a Kubernetes service/workload
// named `<parent>-<subservice>` into one unified service record.
func reconcileKubeNestedModules(svcs map[string]*serviceRecord, bindings repoBindings, deps []domain.InferredDepInfo) {
	var kubeCandidates []*serviceRecord
	var codeCandidates []*serviceRecord
	for _, name := range sortedKeys(svcs) {
		rec := svcs[name]
		if rec == nil || rec.kind != domain.NodeService {
			continue
		}
		if rec.source == "kubernetes" {
			kubeCandidates = append(kubeCandidates, rec)
		} else if (rec.source == "code-marker" || rec.source == "directory") &&
			rec.rootPath != "" && len(rec.kubeNamespaces) == 0 && !rec.hasExplicitR {
			codeCandidates = append(codeCandidates, rec)
		}
	}
	if len(kubeCandidates) == 0 || len(codeCandidates) == 0 {
		return
	}

	kubeMatches := map[string][]*serviceRecord{}
	codeMatches := map[string][]*serviceRecord{}
	for _, ks := range kubeCandidates {
		for _, cs := range codeCandidates {
			if ks.name == cs.name {
				continue
			}
			if ks.rootPath != "" && !isKubeManifestRoot(ks.rootPath) && !strings.HasPrefix(ks.rootPath, cs.rootPath+"/") {
				continue
			}
			if matchesKubeNestedModuleName(ks.name, cs.name, cs.rootPath) {
				kubeMatches[ks.name] = append(kubeMatches[ks.name], cs)
				codeMatches[cs.name] = append(codeMatches[cs.name], ks)
			}
		}
	}

	rewrites := map[string]string{}
	for _, ks := range kubeCandidates {
		matchedCodes := kubeMatches[ks.name]
		if len(matchedCodes) != 1 {
			continue
		}
		cs := matchedCodes[0]
		if len(codeMatches[cs.name]) != 1 {
			continue
		}
		mergeServiceRecords(ks, cs)
		ks.rootPath = cs.rootPath
		ks.imageOnly = false
		rewrites[cs.name] = ks.name
		delete(svcs, cs.name)
	}
	if len(rewrites) == 0 {
		return
	}
	for k, target := range bindings {
		if to, ok := rewrites[target]; ok {
			bindings[k] = to
		}
	}
	for i := range deps {
		if to, ok := rewrites[deps[i].Consumer]; ok {
			deps[i].Consumer = to
		}
		if to, ok := rewrites[deps[i].Producer]; ok {
			deps[i].Producer = to
		}
	}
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
