package discovery

import (
	"cmp"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// RouteMove links two registrations to the same named handler location.
// Matching names cannot establish that requests still behave alike.
type RouteMove struct {
	Route         string      `json:"route"`
	Registration  string      `json:"registration"`
	BaseHandler   HandlerSpan `json:"base_handler"`
	TargetHandler HandlerSpan `json:"target_handler"`
}

// RouteRemoval describes a base registration absent from the current source
// scan. Service renames and dynamic registrations can also cause a disappearance.
// This evidence is advisory and does not establish a breaking contract change.
type RouteRemoval struct {
	SDKRequests    []SDKRequest             `json:"-"` // Possible requests in the base SDK, independent of application callers.
	PossibleMove   *RouteMove               `json:"possible_move,omitempty"`
	ServiceName    string                   `json:"service_name"`
	Route          string                   `json:"route"`
	Location       string                   `json:"location"`
	Operation      string                   `json:"operation,omitempty"`
	SpecPath       string                   `json:"spec_path,omitempty"`
	Guidance       string                   `json:"guidance,omitempty"`
	TestReferences []string                 `json:"test_references,omitempty"`
	Probes         []ProbeReference         `json:"probes,omitempty"`
	Callers        []domain.InferredDepInfo `json:"callers,omitempty"`
}

// RouteIndex retains only source registrations and their base evidence.
type RouteIndex struct {
	responses map[string]map[string]responseEnvelope
	reads     map[string][]ResponseRead
	routes    []RouteRemoval
	unmatched []int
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

	index.responses = result.envelopes
	index.reads = result.ResponseReads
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
			r := RouteRemoval{ServiceName: service, Route: route, Location: location, SDKRequests: result.SDKRequests[service][route]}
			// A probe is weak evidence of a caller. Removing its actual
			// registration can still cause a rollout to fail.
			if isProbe(shape) {
				r.Guidance = "Check readiness, liveness, startup and monitoring configuration for this path before removing the handler."
			}
			claim(calledOperation{service, shape}, i)
			m, matched := matches[registration{service, route}]
			if !matched {
				// A conflicting pair of possible spec matches is not
				// evidence that a route lacks a matched contract.
				index.unmatched = append(index.unmatched, i)
			}
			if m.Operation != "" && (m.Location == "" || m.Location == location) {
				r.Operation, r.SpecPath = m.Operation, m.SpecPath
				claim(calledOperation{service, reviewRouteShape(m.Operation)}, i)
			}
			index.routes = append(index.routes, r)
		}
	}
	for _, d := range result.SourceCalls() {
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

// RouteCallers identifies a source registration and the callers in its base revision.
type RouteCallers struct {
	ServiceName, Route, Location string
	Callers                      []domain.InferredDepInfo
}

// UnmatchedRouteCallers returns registrations with known callers, no matching
// base spec, and no removal in the completed route comparison.
func (base *RouteIndex) UnmatchedRouteCallers(removed []RouteRemoval) []RouteCallers {
	missing := make(map[calledOperation]bool, len(removed))
	for _, r := range removed {
		missing[calledOperation{r.ServiceName, r.Route}] = true
	}
	var out []RouteCallers
	for _, i := range base.unmatched {
		r := base.routes[i]
		if len(r.Callers) != 0 && !missing[calledOperation{r.ServiceName, r.Route}] {
			out = append(out, RouteCallers{r.ServiceName, r.Route, r.Location, cloneRouteCallers(r.Callers)})
		}
	}
	return out
}

func cloneRouteCallers(callers []domain.InferredDepInfo) []domain.InferredDepInfo {
	out := slices.Clone(callers)
	for i := range out {
		out[i].UsedFields = slices.Clone(out[i].UsedFields)
	}
	return out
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
		r.Callers = cloneRouteCallers(r.Callers)
		missing = append(missing, r)
	}
	return missing
}

// ResponseMapChange retains shared evidence once per registered operation.
// A caller of this operation need not use any of the missing keys.
type ResponseMapChange struct {
	ChangedTypes  []ResponseTypeChange      `json:"changed_types,omitempty"`
	NewReads      []NewResponseRead         `json:"new_reads,omitempty"`
	BaseDeclared  bool                      `json:"base_declared,omitempty"`
	MadeOptional  []OptionalResponseKey     `json:"made_optional,omitempty"`
	PossibleReads map[string][]ResponseRead `json:"-"`
	ServiceName   string                    `json:"service_name"`
	Route         string                    `json:"route"`
	Location      string                    `json:"registration"`
	Operation     string                    `json:"operation,omitempty"`
	SpecPath      string                    `json:"spec_path,omitempty"`
	Base          string                    `json:"base"`
	Target        string                    `json:"target,omitempty"`
	Unresolved    bool                      `json:"unresolved,omitempty"`
	Removed       []GoResponseKey           `json:"removed,omitempty"`
	Callers       []domain.InferredDepInfo  `json:"callers,omitempty"`
}

// WriterRisk covers losses and gaps in the base client's response.
// A client reading an added key warrants a rollout test, even though
// publishing the compatible addition can proceed independently.
func (c ResponseMapChange) WriterRisk() bool {
	return c.Unresolved || len(c.Removed) > 0 || len(c.MadeOptional) > 0 || len(c.ChangedTypes) > 0
}

// ResponseTypeChange compares JSON value types at the same top-level key.
type ResponseTypeChange struct {
	GoResponseKey
	Target     string `json:"target"`
	TargetType string `json:"target_type"`
}

// OptionalResponseKey was always included by the old writer. The new
// field tag permits omission, which depends on the actual value.
type OptionalResponseKey struct {
	GoResponseKey
	Target string `json:"target"`
}

// ResponseChanges compares known key sets on surviving registrations only.
// Losing track of a writer is a coverage gap, never evidence of key loss.
func (base *RouteIndex) ResponseChanges(current *AutoDetectResult) (changes []ResponseMapChange, compared int) {
	if base == nil || current == nil || len(base.responses) == 0 {
		return nil, 0
	}
	// Match the registration comparison even if a path parameter was
	// renamed. Multiple candidates for one shape make the writer unknown.
	targets := map[calledOperation]string{}
	for service, routes := range current.RouteLocations {
		if len(base.responses[service]) == 0 {
			continue
		}
		for route := range routes {
			key := calledOperation{service, reviewRouteShape(route)}
			if _, exists := targets[key]; exists {
				targets[key] = ""
			} else {
				targets[key] = route
			}
		}
	}
	var rollout rolloutIndex
	for _, r := range base.routes {
		before := base.responses[r.ServiceName][r.Route]
		if before.literal == nil {
			continue
		}
		target, present := targets[calledOperation{r.ServiceName, reviewRouteShape(r.Route)}]
		if !present {
			continue // Reported separately as a removed registration.
		}
		change := ResponseMapChange{ServiceName: r.ServiceName, Route: r.Route, Location: r.Location,
			Operation: r.Operation, SpecPath: r.SpecPath, Base: before.literal.location, BaseDeclared: before.literal.declared}
		after := current.envelopes[r.ServiceName][target].literal
		if after == nil {
			change.Unresolved = true
		} else {
			compared++
			change.Target = after.location
			for _, key := range before.responseKeys() {
				if after.keys[key.Field] == "" {
					change.Removed = append(change.Removed, key)
				} else if !key.Optional && after.optional[key.Field] {
					change.MadeOptional = append(change.MadeOptional, OptionalResponseKey{key, after.keys[key.Field]})
				} else if typ := after.jsonTypes[key.Field]; typ != "" && key.JSONType != "" && typ != key.JSONType {
					change.ChangedTypes = append(change.ChangedTypes, ResponseTypeChange{key, after.keys[key.Field], typ})
				}
			}
			change.NewReads = rollout.addedReads(base, r, target, current)
			if !change.WriterRisk() && len(change.NewReads) == 0 {
				continue
			}
		}
		if change.WriterRisk() {
			change.Callers = cloneRouteCallers(r.Callers)
			change.PossibleReads = base.reads
		}
		changes = append(changes, change)
	}
	return
}

// RouteRequests separates SDK request sites from application callers.
type RouteRequests struct {
	RouteCallers
	SDKRequests []SDKRequest
}

// AddedRouteRequests selects new registrations on known providers.
// A path parameter rename alone preserves the route shape.
func (base *RouteIndex) AddedRouteRequests(current *RouteIndex) []RouteRequests {
	known := map[string]bool{}
	seen := map[calledOperation]bool{}
	for _, r := range base.routes {
		known[r.ServiceName] = true
		seen[calledOperation{r.ServiceName, reviewRouteShape(r.Route)}] = true
	}
	var out []RouteRequests
	for i, r := range current.routes {
		if (len(r.Callers) == 0 && len(r.SDKRequests) == 0) || !known[r.ServiceName] || seen[calledOperation{r.ServiceName, reviewRouteShape(r.Route)}] {
			continue
		}
		// Keep the existing source-only scope for application calls.
		// A new documented operation can still leave an updated SDK
		// unable to talk to the previous server. Require an exact key.
		if _, unmatched := slices.BinarySearch(current.unmatched, i); !unmatched {
			if len(r.SDKRequests) == 0 || r.Operation != r.Route {
				continue
			}
			r.Callers = nil
		}
		out = append(out, RouteRequests{
			RouteCallers: RouteCallers{r.ServiceName, r.Route, r.Location, cloneRouteCallers(r.Callers)},
			SDKRequests:  slices.Clone(r.SDKRequests),
		})
	}
	return out
}
