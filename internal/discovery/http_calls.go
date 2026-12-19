package discovery

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/topology"
)

// Calls retain just enough of the source to look up an operation. Never
// include the request URL, body, or argument expressions in scan evidence.
type httpCall struct {
	key, host, env, location string
}

func isProbe(key string) bool {
	switch key {
	case "GET /health", "GET /healthz", "GET /ready", "GET /readyz", "GET /livez", "GET /metrics":
		return true
	}
	return false
}

// Keep newlines and byte offsets intact for location diagnostics. Later
// checks for URLs, environment keys and proxy hints also skip these comments.
func maskComment(src string, masked []byte, start, end int) []byte {
	if masked == nil {
		masked = []byte(src)
	}
	for i := start; i < end; i++ {
		if masked[i] != '\n' {
			masked[i] = ' '
		}
	}
	return masked
}

// A leading placeholder represents a dynamic base URL. Retain its origin
// when it comes from a named environment variable.
func splitOrigin(raw string) (path, env string) {
	if strings.HasPrefix(raw, "{") {
		if key, rest, ok := strings.Cut(raw[1:], "}"); ok {
			return rest, key
		}
	}
	return raw, ""
}

func (sig *codeSignals) addCall(method, raw, env, location string) {
	var host string
	raw, _, _ = strings.Cut(raw, "?")
	raw, _, _ = strings.Cut(raw, "#")
	if strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://") {
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || u.Hostname() == "" {
			return
		}
		host, raw = strings.ToLower(u.Hostname()), u.Path
	}
	// An absolute URL's decoded Path may contain delimiters that were
	// escaped in the original text. Don't turn those into a different
	// operation or include control characters in a source location report.
	if strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "?#") {
		return
	}
	for _, r := range raw {
		if r <= ' ' || r == '\x7f' {
			return
		}
	}
	// A bare root carries no identifying path. Only consider an explicit
	// address, never a path-only match to whichever server has GET /.
	if path := normalizeRoutePath(raw); path != "" && (path != "/" || host != "" || env != "") {
		sig.calls = append(sig.calls, httpCall{key: method + " " + path, host: host, env: env, location: location})
	}
}

func (sig *codeSignals) addRoute(method, path, file string, line int) {
	path = normalizeRoutePath(path)
	if path == "" {
		return
	}
	key := method + " " + path
	if !sig.routes[key] {
		sig.locations[key] = fmt.Sprintf("%s:%d", file, line)
		sig.routes[key] = true
	} else if sig.locations[key] != fmt.Sprintf("%s:%d", file, line) {
		// One representative registration cannot establish the response
		// shape of several different handlers for the same operation.
		if sig.duplicateRoutes == nil {
			sig.duplicateRoutes = map[string]bool{}
		}
		sig.duplicateRoutes[key] = true
	}
}

// IsHTTPKey reports whether a scanned operation is an HTTP method and path.
func IsHTTPKey(key string) bool {
	method, path, ok := strings.Cut(key, " ")
	return ok && isHTTPMethod(method) && strings.HasPrefix(path, "/")
}

func isHTTPMethod(method string) bool {
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "TRACE":
		return true
	}
	return false
}

// A service may have a route in code which is absent from its contract. Keep
// both indexes, but publish evidence under the contract's parameter spelling.
type httpTarget struct {
	name      string
	routes    map[string]domain.Operation
	hosts     map[string]bool
	basePaths []string
}

// NamedRouteShape removes only identifier names in braces, preserving
// methods and literal path segments for comparisons of unverified routes.
func NamedRouteShape(key string) string {
	return routeShape(key)
}

func routeShape(key string) string {
	return reBraceParam.ReplaceAllString(key, "{}")
}

func httpTargets(svcs map[string]*serviceRecord, signals map[string]*codeSignals, specs []specInventory) []httpTarget {
	byService := map[string]*httpTarget{}
	for name, svc := range svcs {
		if svc.kind == domain.NodeService {
			hosts := map[string]bool{strings.ToLower(name): true}
			for h := range svc.declaredHosts {
				hosts[h] = true
			}
			var basePaths []string
			for _, bp := range svc.declaredBasePaths {
				if bp != "" && !containsString(basePaths, bp) {
					basePaths = append(basePaths, bp)
				}
			}
			byService[name] = &httpTarget{name: name, routes: map[string]domain.Operation{}, hosts: hosts, basePaths: basePaths}
		}
	}
	declared := map[string]map[string]bool{}
	for _, spec := range specs {
		t := byService[spec.service]
		if t == nil {
			continue
		}
		if declared[t.name] == nil {
			declared[t.name] = map[string]bool{}
		}
		for host := range spec.hosts {
			t.hosts[host] = true
		}
		for _, bp := range spec.basePaths {
			if bp != "" && !containsString(t.basePaths, bp) {
				t.basePaths = append(t.basePaths, bp)
			}
		}
		for op := range spec.operations {
			declared[t.name][routeShape(op)] = true
			if method, p, ok := strings.Cut(op, " "); ok {
				for _, bp := range spec.basePaths {
					declared[t.name][routeShape(method+" "+normalizeRoutePath(bp+p))] = true
				}
			}
			t.routes[op] = domain.Operation{Key: op}
		}
	}
	var all []httpTarget
	for name, target := range byService {
		if sig := signals[name]; sig != nil {
			for op := range sig.routes {
				if IsHTTPKey(op) && !declared[name][routeShape(op)] {
					target.routes[op] = domain.Operation{Key: op}
				}
			}
		}
		if len(target.routes) > 0 {
			all = append(all, *target)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].name < all[j].name })
	return all
}

func stripBasePath(opKey, basePath string) (string, bool) {
	if basePath == "" || basePath == "/" {
		return "", false
	}
	method, p, ok := strings.Cut(opKey, " ")
	if !ok {
		return "", false
	}
	if p == basePath {
		return method + " /", true
	}
	if rest, ok := strings.CutPrefix(p, basePath+"/"); ok {
		return method + " /" + rest, true
	}
	return "", false
}

func matchHTTPRouteWithBasePaths(callKey string, routes map[string]domain.Operation, basePaths []string) string {
	if op := topology.MatchContractOp(callKey, routes); op != "" {
		return op
	}
	var matched string
	for _, bp := range basePaths {
		stripped, ok := stripBasePath(callKey, bp)
		if !ok {
			continue
		}
		if op := topology.MatchContractOp(stripped, routes); op != "" {
			if matched != "" && matched != op {
				return ""
			}
			matched = op
		}
	}
	return matched
}

func isGenericBaseEnv(envKey string) bool {
	upper := stripFrontendEnvPrefix(strings.ToUpper(strings.TrimSpace(envKey)))
	switch upper {
	case "API_URL", "BASE_URL", "SERVER_URL", "APP_URL", "BACKEND_URL", "SERVICE_URL",
		"PUBLIC_URL", "SITE_URL", "HTTP_URL", "API_BASE_URL", "API_ENDPOINT",
		"BASE_API_URL", "PUBLIC_API_URL", "BACKEND_API_URL", "GATEWAY_URL",
		"API_HOST", "BASE_HOST", "SERVER_HOST", "BACKEND_HOST", "API_ADDR", "SERVER_ADDR",
		"ENDPOINT", "URL", "BASE", "API":
		return true
	}
	return false
}

func isMultiSegmentPath(opKey string) bool {
	_, p, ok := strings.Cut(opKey, " ")
	if !ok {
		return false
	}
	trimmed := strings.Trim(p, "/")
	if trimmed == "" {
		return false
	}
	return strings.Count(trimmed, "/") >= 1
}

// Require a known operation on exactly one plausible producer. An explicit
// host is authoritative, so external calls cannot bind to a local namesake
// solely because the request paths happen to look alike.
func matchHTTPCall(consumer *serviceRecord, call httpCall, targets []httpTarget, svcs map[string]*serviceRecord, bindings repoBindings) (producer, operation string) {
	hints := consumer.deps
	explicitEnvTarget := ""
	strictEnv := false
	allowEnvFallback := false
	if call.env != "" {
		upperEnv := strings.ToUpper(strings.TrimSpace(call.env))
		if target := consumer.envTargets[upperEnv]; target != "" {
			explicitEnvTarget = target
		} else if dests, explicitDest := consumer.destinations[upperEnv]; explicitDest {
			hints = map[string]bool{}
			for _, name := range dests {
				hints[name] = true
			}
			strictEnv = true
		} else if matched := consumer.envServices(call.env, svcs); len(matched) > 0 {
			hints = map[string]bool{}
			for _, name := range matched {
				hints[name] = true
			}
			strictEnv = true
		} else {
			// Neither env_targets nor envServices matched a service name.
			// Retain explicit consumer.deps as score=2 hints, and allow a score=1
			// unambiguous fallback for generic base-URL env vars on non-probe multi-segment paths.
			hints = consumer.deps
			if isGenericBaseEnv(call.env) && !isProbe(call.key) && isMultiSegmentPath(call.key) {
				allowEnvFallback = true
			} else {
				strictEnv = true
			}
		}
	}
	bound, resolved := bindings.forCaller(call.host, consumer)
	strongest := 0
	for _, target := range targets {
		score := 1
		switch {
		case resolved:
			if target.name != bound {
				continue
			}
			score = 3
		case call.host != "":
			if !svcs[target.name].matchesCodeHost(call.host, consumer, target.hosts) {
				continue
			}
			score = 3
		case explicitEnvTarget != "":
			if !strings.EqualFold(target.name, explicitEnvTarget) {
				continue
			}
			score = 3
		case hints[target.name]:
			score = 2
		case call.env != "" && (strictEnv || !allowEnvFallback):
			continue
		case isProbe(call.key):
			continue
		}
		op := matchHTTPRouteWithBasePaths(call.key, target.routes, target.basePaths)
		if op == "" {
			continue
		}
		if target.name == consumer.name && call.host == "" && call.env == "" {
			return "", ""
		}
		if score > strongest {
			strongest = score
			producer, operation = target.name, op
		} else if score == strongest {
			producer, operation = "", ""
		}
	}
	return producer, operation
}

func addHTTPDependencies(apps []*serviceRecord, svcs map[string]*serviceRecord, signals map[string]*codeSignals, specs []specInventory, res *AutoDetectResult, addDep func(domain.InferredDepInfo)) {
	// A collection or its dynamic item lookup (e.g. /books/{}) could
	// just as easily be an external API. For Go clients without a known
	// origin, require supporting deployment or manifest evidence.
	type pair struct{ from, to string }
	configured := map[pair]bool{}
	for _, d := range res.Dependencies {
		if !strings.HasPrefix(d.Source, "code:") || d.Source == "code:client-snapshot" {
			configured[pair{d.Consumer, d.Producer}] = true
		}
	}

	targets := httpTargets(svcs, signals, specs)
	for _, rec := range apps {
		// Resolve all calls before adding edges so earlier calls cannot
		// silently break ties on later ambiguous routes.
		var edges []domain.InferredDepInfo
		calls := signals[rec.name].calls
		for i, call := range calls {
			if signals[rec.name].opaqueOrigins[call.env] {
				continue
			}
			producer, op := matchHTTPCall(rec, call, targets, svcs, res.serviceBindings)
			if call.host == "" && call.env == "" && rec.language == "go" && strings.Count(strings.TrimSuffix(call.key, "/{}"), "/") == 1 && !configured[pair{rec.name, producer}] {
				continue
			}
			// JS calls arrive in source order. With no column, several calls on
			// one line are ambiguous. Preserve client coordinates for unresolved
			// requests too, but never attribute a property read to a missing route.
			if (i == 0 || calls[i-1].location != call.location) && (i+1 == len(calls) || calls[i+1].location != call.location) {
				clients := &signals[rec.name].clients
				if line := clients.urlLines[call.location]; line > 0 && producer != "" && producer != rec.name {
					if res.URLLines == nil {
						res.URLLines = map[string]int{}
					}
					res.URLLines[call.location] = line
				}
				if sites := clients.invocations[call.location]; len(sites) > 0 {
					if res.ClientCalls == nil {
						res.ClientCalls = map[string][]string{}
					}
					res.ClientCalls[call.location] = sites
				}
				if body := clients.bodies[call.location]; producer != "" && producer != rec.name && body != nil {
					if res.RequestBodies == nil {
						res.RequestBodies = map[string]*RequestLiteral{}
					}
					res.RequestBodies[call.location] = body
				}
				if reads := clients.reads[call.location]; producer != "" && producer != rec.name && len(reads) > 0 {
					if res.ResponseReads == nil {
						res.ResponseReads = map[string][]ResponseRead{}
					}
					res.ResponseReads[call.location] = reads
				}
			}
			if producer != "" && producer != rec.name {
				edges = append(edges, domain.InferredDepInfo{
					Consumer: rec.name, Producer: producer, OperationKey: op, Source: "code:http", Evidence: call.location,
				})
			}
		}
		for _, edge := range edges {
			addDep(edge)
		}
	}
}

func (rec *serviceRecord) matchesCodeHost(host string, caller *serviceRecord, declared map[string]bool) bool {
	if rec == nil {
		return false
	}
	host = strings.TrimSuffix(host, ".")
	canonical := strings.ToLower(rec.name)
	if declared[host] || host == canonical || rec.aliases[host] != "" {
		return rec.matchesCallerNamespace(host, caller)
	}
	name, ns := kubeDNSParts(host)
	return name != "" && (name == canonical || rec.aliases[name] != "") && rec.matchesQualifiedHost(host, name, ns)
}
