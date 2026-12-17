package localreview

import (
	"cmp"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// DynamicPath is a lead for an unresolved trace. It never enters the call
// graph, operation matches, review gate or watch targets. Retain only
// registered routes and source coordinates, never the original request URL.
type DynamicPath struct {
	Consumer   string          `json:"consumer"`
	Call       string          `json:"call"`
	Service    string          `json:"service"`
	Segment    int             `json:"segment"`
	Candidates []PathCandidate `json:"candidates"`
}

type PathCandidate struct {
	Route        string `json:"route"`
	Registration string `json:"registration"`
}

// A relative call such as PUT /orders/{}/assign/{} can select between
// /orders/{id}/assign/team and /orders/{id}/assign/user. Require exactly
// one varying literal segment on one service. A host or environment
// binding, multiple requests on one line, or a resolved call rules this out.
func dynamicPaths(found *discovery.AutoDetectResult) map[string]*DynamicPath {
	used := map[string]bool{}
	for _, dep := range found.SourceCalls() {
		used[dep.Evidence] = true
	}
	var calls []discovery.DiscoveredOutboundCall
	shapes := map[string]*DynamicPath{}
	for _, c := range found.OutboundCalls {
		if c.Protocol != "http" || c.CallSite == "" {
			continue
		}
		if _, seen := used[c.CallSite]; seen {
			used[c.CallSite] = true
			continue
		}
		used[c.CallSite] = false
		if c.TargetHost != "" || c.TargetEnv != "" || !strings.Contains(c.OperationKey, "/{}") || len(c.OperationKey) > 256 {
			continue
		}
		calls = append(calls, c)
		shapes[c.OperationKey] = &DynamicPath{}
	}
	if len(calls) == 0 {
		return nil
	}
	indexPathCandidates(shapes, found.RouteLocations)
	sites := map[string]*DynamicPath{}
	add := func(site string, d *DynamicPath) {
		if _, dup := sites[site]; dup {
			sites[site] = nil
			return
		}
		if site != "" && safeContextHit(ContextHit{Producer: d.Service, Call: site}) {
			sites[site] = d
		}
	}
	for _, c := range calls {
		p := shapes[c.OperationKey]
		if p == nil || len(p.Candidates) < 2 || c.Consumer == p.Service || used[c.CallSite] || !safeContextHit(ContextHit{Producer: p.Service, Consumer: c.Consumer, Call: c.CallSite}) {
			continue
		}
		slices.SortFunc(p.Candidates, func(a, b PathCandidate) int { return cmp.Compare(a.Route, b.Route) })
		d := *p
		d.Call, d.Consumer = c.CallSite, c.Consumer
		add(c.CallSite, &d)
		for _, site := range found.ClientCalls[c.CallSite] {
			add(site, &d)
		}
	}
	return sites
}

func indexPathCandidates(shapes map[string]*DynamicPath, locations map[string]map[string]string) {
	for service, routes := range locations {
		for route, loc := range routes {
			if len(route) > 256 || strings.Contains(route, "*") {
				continue
			}
			shape := discovery.NamedRouteShape(route)
			// A registration already covers the whole pattern. The call
			// was unresolved for another reason, such as competing owners.
			delete(shapes, shape)
			parts := strings.Split(shape, "/")
			if len(parts) < 3 || parts[1] == "{}" {
				continue
			}
			// The first literal segment anchors the search. Replace only one
			// later segment at a time and look up the shape in the call set.
			for i := 2; i < len(parts); i++ {
				literal := parts[i]
				if literal == "" || strings.ContainsAny(literal, "{}") {
					continue
				}
				parts[i] = "{}"
				key := strings.Join(parts, "/")
				parts[i] = literal
				p := shapes[key]
				if p == nil {
					continue
				}
				conflict := p.Service != "" && (p.Service != service || p.Segment != i)
				duplicate := slices.ContainsFunc(p.Candidates, func(c PathCandidate) bool { return discovery.NamedRouteShape(c.Route) == shape })
				if conflict || duplicate || len(p.Candidates) >= 5 || loc == "" ||
					!safeContextHit(ContextHit{Producer: service, Operation: route, Registration: loc}) {
					delete(shapes, key)
					continue
				}
				p.Service, p.Segment = service, i
				p.Candidates = append(p.Candidates, PathCandidate{Route: route, Registration: loc})
			}
		}
	}
}
