package discovery

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

type kubeRef struct {
	kind      string
	namespace string
	name      string
}

type kubeBackendRef struct {
	service  kubeID
	basePath string
}

type kubeHTTPRoute struct {
	namespace  string
	name       string
	hostnames  []string
	parentRefs []kubeRef
	backends   []kubeBackendRef
}

type kubeSecurityPolicy struct {
	namespace    string
	name         string
	targetRefs   []kubeRef
	authBackends []kubeID
}

type kubeWebhookEndpoint struct {
	service kubeID
	path    string
	kind    string
}

type kubeAPIService struct {
	name    string
	group   string
	version string
	service kubeID
}

type kubeManifestExtras struct {
	configMaps          map[kubeID][]kubeID
	configMapOTLP       map[kubeID]map[string]kubeID
	configMapOTLPDup    map[kubeID]bool
	httpRoutes          []kubeHTTPRoute
	securityPolicies    []kubeSecurityPolicy
	webhooks            []kubeWebhookEndpoint
	apiServices         []kubeAPIService
}

var otlpEndpointEnvKeys = []string{
	"OTEL_EXPORTER_OTLP_ENDPOINT",
	"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
	"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
	"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT",
}

func isOTLPEndpointEnvKey(key string) bool {
	switch strings.ToUpper(strings.TrimSpace(key)) {
	case "OTEL_EXPORTER_OTLP_ENDPOINT",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":
		return true
	}
	return false
}

func extractConfigMapOTLPTargets(data map[string]string, ns string) map[string]kubeID {
	var out map[string]kubeID
	for key, raw := range data {
		upper := strings.ToUpper(strings.TrimSpace(key))
		if !isOTLPEndpointEnvKey(upper) {
			continue
		}
		if id, ok := kubeDestination(raw, upper, ns); ok {
			if out == nil {
				out = map[string]kubeID{}
			}
			out[upper] = id
		}
	}
	return out
}

func yamlContentNode(node *yaml.Node) *yaml.Node {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			return nil
		}
		return node.Content[0]
	}
	return node
}

var (
	reKubeClusterDNS = regexp.MustCompile(`(?i)\b([a-z0-9](?:[a-z0-9-]*[a-z0-9])?)\.([a-z0-9](?:[a-z0-9-]*[a-z0-9])?)\.svc(?:\.cluster\.local)?\b`)
	reKubeArgURL     = regexp.MustCompile(`(?i)(?:https?|grpcs?|wss?)://([^\s"'` + "`" + `,;<>()\[\]{}]+)`)
	reKubeConfigURL  = regexp.MustCompile(`(?i)(?:https?|grpcs?|wss?|postgres|postgresql|redis|rediss|mysql|amqp|amqps|nats)://([^\s"'` + "`" + `,;<>()\[\]{}]+)`)
	reConfigHostKey  = regexp.MustCompile(`(?i)^[a-z0-9_.-]*(?:^|_|\.)(?:host|hostname|addr|address|endpoint)$`)
)

func resolveKubeHostToken(rawHost, defaultNS string) (kubeID, bool) {
	rawHost = strings.TrimSpace(rawHost)
	if rawHost == "" || strings.ContainsAny(rawHost, "$@{} \t\r\n") {
		return kubeID{}, false
	}
	// Strip userinfo if present (skip credentials)
	if strings.Contains(rawHost, "@") {
		return kubeID{}, false
	}
	// Strip path/query/fragment and port
	if idx := strings.IndexAny(rawHost, "/?#"); idx >= 0 {
		rawHost = rawHost[:idx]
	}
	u, err := url.Parse("//" + rawHost)
	if err != nil || u.Hostname() == "" {
		return kubeID{}, false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || host == "localhost" || host == "127.0.0.1" || host == "0.0.0.0" || strings.Contains(host, ":") {
		return kubeID{}, false
	}
	ns := defaultNS
	if strings.Contains(host, ".") {
		host, ns = kubeDNSParts(host)
	}
	if !IsValidKubernetesNamespace(host) || !IsValidKubernetesNamespace(ns) {
		return kubeID{}, false
	}
	return kubeID{namespace: ns, name: host}, true
}

func dedupKubeIDs(in []kubeID) []kubeID {
	if len(in) <= 1 {
		return in
	}
	slices.SortFunc(in, func(a, b kubeID) int {
		if a.namespace != b.namespace {
			return strings.Compare(a.namespace, b.namespace)
		}
		return strings.Compare(a.name, b.name)
	})
	return slices.Compact(in)
}

// extractKubeArgTargets extracts candidate cluster service references from container
// command and args entries (e.g., --prometheus-url=http://prometheus-k8s.monitoring.svc:9090/).
func extractKubeArgTargets(entries []string, ns string) []kubeID {
	if len(entries) == 0 {
		return nil
	}
	var out []kubeID
	for _, entry := range entries {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		for _, m := range reKubeArgURL.FindAllStringSubmatch(entry, -1) {
			if len(m) > 1 {
				if id, ok := resolveKubeHostToken(m[1], ns); ok {
					out = append(out, id)
				}
			}
		}
		for _, m := range reKubeClusterDNS.FindAllStringSubmatch(entry, -1) {
			if len(m) > 2 {
				name := strings.ToLower(m[1])
				targetNS := strings.ToLower(m[2])
				if IsValidKubernetesNamespace(name) && IsValidKubernetesNamespace(targetNS) {
					out = append(out, kubeID{namespace: targetNS, name: name})
				}
			}
		}
	}
	return dedupKubeIDs(out)
}

func isSecretLikeKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	for _, suf := range []string{"PASSWORD", "PASSWD", "SECRET", "TOKEN", "_KEY", "PRIVATE_KEY", "API_KEY"} {
		if strings.HasSuffix(upper, suf) {
			return true
		}
	}
	return false
}

// extractConfigMapTextTargets scans mounted ConfigMap data blobs (.cfg/.ini/.yaml/.env)
// for explicit service URLs or <key>_host = <svc> references. It retains only candidate
// (namespace, service) pairs and never returns raw configuration values or secrets.
func extractConfigMapTextTargets(data map[string]string, ns string) []kubeID {
	if len(data) == 0 {
		return nil
	}
	var out []kubeID
	for dataKey, text := range data {
		if isOTLPEndpointEnvKey(dataKey) {
			if id, ok := kubeDestination(text, dataKey, ns); ok {
				out = append(out, id)
			}
		}
		for line := range strings.SplitSeq(text, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") || strings.HasPrefix(trimmed, "//") {
				continue
			}
			// Check key=value or key: value lines
			var key, val string
			hasKV := false
			if k, v, ok := strings.Cut(trimmed, "="); ok && !strings.Contains(k, "://") {
				key = strings.TrimSpace(strings.TrimPrefix(k, "export "))
				val = strings.TrimSpace(v)
				hasKV = true
			} else if k, v, ok := strings.Cut(trimmed, ":"); ok && !strings.Contains(k, "://") {
				key = strings.TrimSpace(strings.TrimPrefix(k, "- "))
				val = strings.TrimSpace(v)
				hasKV = true
			}
			if hasKV {
				if isSecretLikeKey(key) || isCORSEnvVar(key) {
					continue
				}
				// Strip inline comments after whitespace
				if idx := strings.Index(val, " #"); idx >= 0 {
					val = strings.TrimSpace(val[:idx])
				}
				val = strings.Trim(val, `"'`)
				if reConfigHostKey.MatchString(key) && val != "" && !strings.Contains(val, "://") {
					if id, ok := resolveKubeHostToken(val, ns); ok {
						out = append(out, id)
					}
				}
			}
			for _, m := range reKubeConfigURL.FindAllStringSubmatch(trimmed, -1) {
				if len(m) > 1 {
					if id, ok := resolveKubeHostToken(m[1], ns); ok {
						out = append(out, id)
					}
				}
			}
		}
	}
	return dedupKubeIDs(out)
}

func parseKubeHTTPRoute(defaultNS string, node *yaml.Node) *kubeHTTPRoute {
	var doc struct {
		Metadata kubeMetadata `yaml:"metadata"`
		Spec     struct {
			ParentRefs []struct {
				Kind      string `yaml:"kind"`
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"parentRefs"`
			Hostnames []string `yaml:"hostnames"`
			Rules     []struct {
				Matches []struct {
					Path struct {
						Type  string `yaml:"type"`
						Value string `yaml:"value"`
					} `yaml:"path"`
				} `yaml:"matches"`
				BackendRefs []struct {
					Kind      string `yaml:"kind"`
					Name      string `yaml:"name"`
					Namespace string `yaml:"namespace"`
				} `yaml:"backendRefs"`
			} `yaml:"rules"`
		} `yaml:"spec"`
	}
	if err := node.Decode(&doc); err != nil {
		return nil
	}
	ns := doc.Metadata.Namespace
	if ns == "" {
		ns = defaultNS
	}
	if ns == "" {
		ns = "default"
	}
	route := &kubeHTTPRoute{
		namespace: ns,
		name:      strings.TrimSpace(doc.Metadata.Name),
	}
	for _, rawHost := range doc.Spec.Hostnames {
		h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawHost), "."))
		if h == "" || h == "localhost" || h == "127.0.0.1" || strings.ContainsAny(h, "*?{} \t\r\n") {
			continue
		}
		route.hostnames = append(route.hostnames, h)
	}
	for _, pref := range doc.Spec.ParentRefs {
		name := strings.TrimSpace(pref.Name)
		if name == "" {
			continue
		}
		pns := strings.TrimSpace(pref.Namespace)
		if pns == "" {
			pns = ns
		}
		kind := strings.TrimSpace(pref.Kind)
		if kind == "" {
			kind = "Gateway"
		}
		route.parentRefs = append(route.parentRefs, kubeRef{kind: kind, namespace: pns, name: name})
	}
	for _, rule := range doc.Spec.Rules {
		var basePaths []string
		for _, m := range rule.Matches {
			if bp := cleanServerBasePath(m.Path.Value); bp != "" && bp != "/" && !containsString(basePaths, bp) {
				basePaths = append(basePaths, bp)
			}
		}
		if len(basePaths) == 0 {
			basePaths = []string{""}
		}
		for _, bref := range rule.BackendRefs {
			if bref.Kind != "" && bref.Kind != "Service" {
				continue
			}
			bname := strings.TrimSpace(bref.Name)
			if bname == "" {
				continue
			}
			bns := strings.TrimSpace(bref.Namespace)
			if bns == "" {
				bns = ns
			}
			for _, bp := range basePaths {
				route.backends = append(route.backends, kubeBackendRef{
					service:  kubeID{namespace: bns, name: bname},
					basePath: bp,
				})
			}
		}
	}
	if len(route.backends) == 0 && len(route.hostnames) == 0 {
		return nil
	}
	return route
}

func parseKubeSecurityPolicy(defaultNS string, node *yaml.Node) *kubeSecurityPolicy {
	type targetRefYAML struct {
		Group string `yaml:"group"`
		Kind  string `yaml:"kind"`
		Name  string `yaml:"name"`
	}
	type backendRefYAML struct {
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	}
	type extAuthBackendYAML struct {
		BackendRef  *backendRefYAML  `yaml:"backendRef"`
		BackendRefs []backendRefYAML `yaml:"backendRefs"`
	}
	var doc struct {
		Metadata kubeMetadata `yaml:"metadata"`
		Spec     struct {
			TargetRef  *targetRefYAML  `yaml:"targetRef"`
			TargetRefs []targetRefYAML `yaml:"targetRefs"`
			ExtAuth    *struct {
				HTTP *extAuthBackendYAML `yaml:"http"`
				GRPC *extAuthBackendYAML `yaml:"grpc"`
			} `yaml:"extAuth"`
		} `yaml:"spec"`
	}
	if err := node.Decode(&doc); err != nil || doc.Spec.ExtAuth == nil {
		return nil
	}
	ns := doc.Metadata.Namespace
	if ns == "" {
		ns = defaultNS
	}
	if ns == "" {
		ns = "default"
	}
	sp := &kubeSecurityPolicy{
		namespace: ns,
		name:      strings.TrimSpace(doc.Metadata.Name),
	}
	addTarget := func(tr targetRefYAML) {
		name := strings.TrimSpace(tr.Name)
		kind := strings.TrimSpace(tr.Kind)
		if name != "" && kind != "" {
			sp.targetRefs = append(sp.targetRefs, kubeRef{kind: kind, namespace: ns, name: name})
		}
	}
	if doc.Spec.TargetRef != nil {
		addTarget(*doc.Spec.TargetRef)
	}
	for _, tr := range doc.Spec.TargetRefs {
		addTarget(tr)
	}
	addBackend := func(br backendRefYAML) {
		if br.Kind != "" && br.Kind != "Service" {
			return
		}
		name := strings.TrimSpace(br.Name)
		if name == "" {
			return
		}
		bns := strings.TrimSpace(br.Namespace)
		if bns == "" {
			bns = ns
		}
		sp.authBackends = append(sp.authBackends, kubeID{namespace: bns, name: name})
	}
	for _, section := range []*extAuthBackendYAML{doc.Spec.ExtAuth.HTTP, doc.Spec.ExtAuth.GRPC} {
		if section == nil {
			continue
		}
		if section.BackendRef != nil {
			addBackend(*section.BackendRef)
		}
		for _, br := range section.BackendRefs {
			addBackend(br)
		}
	}
	sp.authBackends = dedupKubeIDs(sp.authBackends)
	if len(sp.targetRefs) == 0 || len(sp.authBackends) == 0 {
		return nil
	}
	return sp
}

func parseKubeAdmissionWebhook(node *yaml.Node) []kubeWebhookEndpoint {
	var doc struct {
		Kind     string `yaml:"kind"`
		Webhooks []struct {
			Name         string `yaml:"name"`
			ClientConfig struct {
				Service *struct {
					Name      string `yaml:"name"`
					Namespace string `yaml:"namespace"`
					Path      string `yaml:"path"`
				} `yaml:"service"`
			} `yaml:"clientConfig"`
		} `yaml:"webhooks"`
	}
	if err := node.Decode(&doc); err != nil {
		return nil
	}
	var out []kubeWebhookEndpoint
	for _, wh := range doc.Webhooks {
		if wh.ClientConfig.Service == nil {
			continue
		}
		name := strings.TrimSpace(wh.ClientConfig.Service.Name)
		if name == "" {
			continue
		}
		ns := strings.TrimSpace(wh.ClientConfig.Service.Namespace)
		if ns == "" {
			ns = "default"
		}
		p := strings.TrimSpace(wh.ClientConfig.Service.Path)
		if p == "" {
			p = "/"
		}
		if norm := normalizeRoutePath(p); norm != "" {
			out = append(out, kubeWebhookEndpoint{
				service: kubeID{namespace: ns, name: name},
				path:    norm,
				kind:    doc.Kind,
			})
		}
	}
	return out
}

func parseKubeAPIService(node *yaml.Node) *kubeAPIService {
	var doc struct {
		Metadata kubeMetadata `yaml:"metadata"`
		Spec     struct {
			Group   string `yaml:"group"`
			Version string `yaml:"version"`
			Service *struct {
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"service"`
		} `yaml:"spec"`
	}
	if err := node.Decode(&doc); err != nil || doc.Spec.Service == nil {
		return nil
	}
	name := strings.TrimSpace(doc.Spec.Service.Name)
	if name == "" {
		return nil
	}
	ns := strings.TrimSpace(doc.Spec.Service.Namespace)
	if ns == "" {
		ns = "default"
	}
	return &kubeAPIService{
		name:    strings.TrimSpace(doc.Metadata.Name),
		group:   strings.TrimSpace(doc.Spec.Group),
		version: strings.TrimSpace(doc.Spec.Version),
		service: kubeID{namespace: ns, name: name},
	}
}
