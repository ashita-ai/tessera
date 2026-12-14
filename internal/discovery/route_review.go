package discovery

import (
	"cmp"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// RouteRemoval describes a base registration absent from the current source
// scan. Service renames and dynamic registrations can also cause a disappearance.
// This evidence is advisory and does not establish a breaking contract change.
type RouteRemoval struct {
	ServiceName string                   `json:"service_name"`
	Route       string                   `json:"route"`
	Location    string                   `json:"location"`
	Operation   string                   `json:"operation,omitempty"`
	SpecPath    string                   `json:"spec_path,omitempty"`
	Guidance    string                   `json:"guidance,omitempty"`
	Probes      []ProbeReference         `json:"probes,omitempty"`
	Callers     []domain.InferredDepInfo `json:"callers,omitempty"`
}

// RouteIndex retains only source registrations and their base evidence.
type RouteIndex struct {
	routes []RouteRemoval
}

func reviewRouteShape(key string) string {
	method, path, ok := strings.Cut(key, " ")
	if !ok || !isHTTPMethod(method) || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " ?#\r\n\t") {
		return ""
	}
	key = method + " " + normalizeRoutePath(path)
	return routeShape(key)
}

// NewRouteIndex captures HTTP registrations even when a service has no spec
// or known callers. A spec or a wildcard dependency alone is not a registration.
func NewRouteIndex(result *AutoDetectResult) *RouteIndex {
	index := &RouteIndex{}
	if result == nil {
		return index
	}

	type registration struct{ service, route string }
	matches := map[registration]domain.RouteMatch{}
	for _, m := range result.RouteMatches {
		method, _, _ := strings.Cut(m.Route, " ")
		if m.SpecPath == "" || strings.HasPrefix(m.SpecPath, "inferred:") ||
			!strings.HasPrefix(reviewRouteShape(m.Operation), method+" ") {
			continue
		}
		key := registration{m.ServiceName, m.Route}
		if previous, exists := matches[key]; exists && previous != m {
			m = domain.RouteMatch{}
		}
		matches[key] = m
	}

	// An explicit match can remove a documented server prefix. Index both
	// names, but never assign a caller to one of several possible handlers.
	owners := map[calledOperation]int{}
	claim := func(key calledOperation, i int) {
		if prior, exists := owners[key]; exists && prior != i {
			i = -1
		}
		owners[key] = i
	}
	for _, service := range sortedKeys(result.RouteLocations) {
		routes := result.RouteLocations[service]
		for _, route := range sortedKeys(routes) {
			shape := reviewRouteShape(route)
			location := routes[route]
			if service == "" || shape == "" || location == "" {
				continue
			}
			i := len(index.routes)
			r := RouteRemoval{ServiceName: service, Route: route, Location: location}
			// A probe is weak evidence of a caller. Removing its actual
			// registration can still cause a rollout to fail.
			if isProbe(shape) {
				r.Guidance = "Check readiness, liveness, startup and monitoring configuration for this path before removing the handler."
			}
			claim(calledOperation{service, shape}, i)
			m := matches[registration{service, route}]
			if m.Operation != "" && (m.Location == "" || m.Location == location) {
				r.Operation, r.SpecPath = m.Operation, m.SpecPath
				claim(calledOperation{service, reviewRouteShape(m.Operation)}, i)
			}
			index.routes = append(index.routes, r)
		}
	}
	for _, d := range result.Dependencies {
		if d.Source != "code:http" || d.Consumer == "" || d.Consumer == d.Producer || d.Evidence == "" || isProbe(reviewRouteShape(d.OperationKey)) ||
			strings.Contains(d.OperationKey, "*") || strings.Contains(d.OperationKey, "{}") {
			continue
		}
		i, ok := owners[calledOperation{d.Producer, reviewRouteShape(d.OperationKey)}]
		if !ok || i < 0 {
			continue
		}
		d.UsedFields = slices.Clone(d.UsedFields)
		index.routes[i].Callers = append(index.routes[i].Callers, d)
	}
	for _, route := range index.routes {
		slices.SortFunc(route.Callers, func(a, b domain.InferredDepInfo) int {
			return cmp.Or(cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.OperationKey, b.OperationKey),
				cmp.Compare(a.Evidence, b.Evidence), slices.Compare(a.UsedFields, b.UsedFields))
		})
	}
	return index
}

// MissingFrom compares the same service, verb and registered path shape.
// Handler locations, parameter spelling and current documentation may change.
func (base *RouteIndex) MissingFrom(current *AutoDetectResult) []RouteRemoval {
	if base == nil || current == nil {
		return nil
	}
	present := map[calledOperation]bool{}
	for service, routes := range current.RouteLocations {
		for route := range routes {
			present[calledOperation{service, reviewRouteShape(route)}] = true
		}
	}
	var missing []RouteRemoval
	for _, r := range base.routes {
		if present[calledOperation{r.ServiceName, reviewRouteShape(r.Route)}] {
			continue
		}
		r.Callers = slices.Clone(r.Callers)
		for i := range r.Callers {
			r.Callers[i].UsedFields = slices.Clone(r.Callers[i].UsedFields)
		}
		missing = append(missing, r)
	}
	return missing
}
