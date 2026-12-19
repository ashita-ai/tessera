package localreview

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/mcp"
)

// Counts refer to visible local registrations, before query or page filters.
// An unmatched registration can also have competing or invalid documents.
type HTTPRouteCoverage struct {
	Matched              int                      `json:"matched"`
	Unmatched            int                      `json:"unmatched"`
	Outside              int                      `json:"outside"`
	Unverified           int                      `json:"unverified"`
	UnmatchedWithCallers int                      `json:"unmatched_with_callers"`
	UnmatchedArguments   *mcp.RouteContextRequest `json:"unmatched_arguments,omitempty"`
}

func (h ContextHit) routeID() routeIdentity {
	return routeIdentity{h.Producer, cmp.Or(h.Route, h.Operation), h.Registration}
}

func (h ContextHit) localHTTPCaller() bool {
	return h.Source == "code:http" && h.Consumer != "" && h.Call != ""
}

// Project only trusted diagnostic codes. Parser messages and arbitrary
// document content never belong in local context. An invalid document can
// suppress matches across the entire service, including otherwise valid paths.
func routeIssues(found *discovery.AutoDetectResult) func(string, string) string {
	services := map[string]string{}
	routes := map[reviewOperation]string{}
	for _, spec := range found.Specs {
		if spec.Protocol == domain.ProtocolOpenAPI && !strings.HasPrefix(spec.RelPath, "inferred:") {
			services[spec.ServiceName] = "NO_UNIQUE_MATCH"
		}
	}
	for _, f := range found.ImplementationFindings {
		switch f.Code {
		case "INVALID_OPENAPI", "ROUTE_PREFIX_UNVERIFIED":
			services[f.ServiceName] = f.Code
		case "UNDOCUMENTED_ROUTE", "CALLED_ROUTE_UNDOCUMENTED":
			routes[reviewOperation{f.ServiceName, f.Operation}] = "UNDOCUMENTED_ROUTE"
		}
	}
	return func(service, route string) string {
		if !discovery.IsHTTPKey(route) {
			return ""
		}
		if services[service] == "INVALID_OPENAPI" {
			return "INVALID_OPENAPI"
		}
		return cmp.Or(routes[reviewOperation{service, route}], services[service], "NO_OPENAPI_DOCUMENT")
	}
}

func (h ContextHit) coverageState() string {
	if h.SpecPath != "" {
		return "matched"
	}
	if h.RouteIssue == "UNDOCUMENTED_ROUTE" {
		return "outside"
	}
	return "unverified"
}

func countHTTPRoutes(hits []ContextHit) *HTTPRouteCoverage {
	var totals HTTPRouteCoverage
	seen := map[routeIdentity]bool{}
	for _, hit := range hits {
		id := hit.routeID()
		if id.registration == "" || !discovery.IsHTTPKey(id.operation) {
			continue
		}
		called, exists := seen[id]
		if !exists {
			switch hit.coverageState() {
			case "matched":
				totals.Matched++
			case "outside":
				totals.Outside++
			case "unverified":
				totals.Unverified++
			}
		}
		if !called && hit.localHTTPCaller() {
			called = true
			if hit.SpecPath == "" {
				totals.UnmatchedWithCallers++
			}
		}
		seen[id] = called
	}
	if len(seen) == 0 {
		return nil
	}
	totals.Unmatched = totals.Outside + totals.Unverified
	if totals.Unmatched > 0 {
		totals.UnmatchedArguments = &mcp.RouteContextRequest{Coverage: "unmatched"}
	}
	return &totals
}

// RouteContext groups the same sanitized evidence as ordinary context search.
// Filter only after counting local consumers. A query for one client must
// not hide the fact that other clients use the same route.
func (p *Project) RouteContext(ctx context.Context, req mcp.RouteContextRequest) (any, error) {
	switch req.Coverage {
	case "all", "matched", "unmatched", "outside", "unverified":
	default:
		return nil, errors.New("unknown route coverage filter")
	}
	if req.CallerCheck != "" && req.CallerCheck != "present" && req.CallerCheck != "missing" ||
		req.Limit < 1 || req.Limit > 20 || req.Offset < 0 || !safeContextHit(ContextHit{Producer: "local", Operation: req.Query}) {
		return nil, errors.New("use a short route query, a valid coverage and caller filter, and a valid page")
	}
	idx, err := p.localContext(ctx)
	if err != nil {
		return nil, err
	}
	r := idx.base
	r.Unknowns = slices.Clone(r.Unknowns)
	r.Results = []ContextHit{}
	q := strings.ToLower(strings.TrimSpace(req.Query))
	samples := map[routeIdentity]ContextHit{}
	callers := map[routeIdentity]map[string]bool{}
	widths := map[string]int{}
	seen := map[routeIdentity]bool{}
	for _, hit := range idx.base.Results {
		id := hit.routeID()
		if id.registration == "" || !discovery.IsHTTPKey(id.operation) {
			continue
		}
		if !seen[id] {
			widths[id.registration]++
			seen[id] = true
		}
		switch req.Coverage {
		case "all", hit.coverageState():
		case "unmatched":
			if hit.SpecPath != "" {
				continue
			}
		default:
			continue
		}
		if hit.localHTTPCaller() {
			if callers[id] == nil {
				callers[id] = map[string]bool{}
			}
			callers[id][hit.Consumer] = true
		}
		hit.SDK, hit.SDKRequests, hit.Collector = nil, nil, nil
		if !hit.matches(q) {
			continue
		}
		if old, ok := samples[id]; !ok || cmp.Or(cmp.Compare(hit.Consumer, old.Consumer), cmp.Compare(hit.Call, old.Call)) < 0 {
			samples[id] = hit
		}
	}
	for id, hit := range samples {
		n := len(callers[id])
		if req.CallerCheck == "missing" && n > 0 || req.CallerCheck == "present" && n == 0 {
			continue
		}
		hit.StaticCallers = &n
		r.Results = append(r.Results, hit)
	}
	r.finalize(q, req.Limit, req.Offset, p.SourceOnly())
	r.Unknowns = append(r.Unknowns, "One row per local HTTP registration. Static callers count distinct local consumers, with one example site. Unmatched routes may have missing, invalid or competing contracts or different mount paths.")
	if r.NextOffset != 0 {
		req.Offset = r.NextOffset
		r.Next = &req
	}
	check := &TrafficPreflight{Limit: 1}
	if !p.SourceOnly() && reviewObjectID.MatchString(p.base) {
		check.ExpectedBase = p.base
	}
	sites := map[mcp.SourceLocation]bool{}
	for _, hit := range r.Results {
		if check.addRegistration(sites, hit.Registration, widths[hit.Registration]) {
			r.OmittedSites++
		}
	}
	if len(check.Locations) > 0 {
		r.Preflight = check
		if check.Limit > 1 {
			r.Unknowns = append(r.Unknowns, "Shared registration. Match by operation and producer. Follow impact.next_offset if needed.")
		}
		r.NextAction = "Pass preflight_arguments to tessera_preflight to verify these registrations and inspect their callers."
	} else if r.TotalMatches == 0 {
		r.NextAction = "No visible HTTP registrations match these filters. Try route_coverage all without caller_check or query."
	}
	return r, nil
}
