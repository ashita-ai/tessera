package cli

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// Only immutable, pinned projects reuse an impact index. Hold coordinates
// and identifiers, never the source tree, documents or parser diagnostics.
type impactIndex struct {
	hits    map[reviewOperation]*impactHit
	invalid bool
}

type impactReport struct {
	Scope      string       `json:"scope"`
	Commit     string       `json:"commit,omitempty"`
	Status     string       `json:"status"`
	Total      int          `json:"total_matches"`
	NextOffset int          `json:"next_offset,omitempty"`
	Results    []*impactHit `json:"results"`
	Unknowns   []string     `json:"unknowns"`
	NextAction string       `json:"next_action"`
}

type impactHit struct {
	linked        bool
	ambiguous     bool
	Service       string               `json:"service"`
	Operation     string               `json:"operation"`
	MatchedBy     []string             `json:"matched_by"`
	Contract      string               `json:"contract_state"`
	Registrations []impactRegistration `json:"registrations,omitempty"`
	Specs         []impactSpec         `json:"contracts,omitempty"`
	Calls         []agentCall          `json:"call_sites"`
	Omitted       int                  `json:"omitted_sites,omitempty"`
	Watch         *impactWatch         `json:"watch_arguments,omitempty"`
}

type impactRegistration struct {
	Location string                 `json:"location"`
	Handler  *discovery.HandlerSpan `json:"handler,omitempty"`
}

type impactSpec struct {
	Path         string                  `json:"path"`
	Valid        bool                    `json:"valid"`
	Declarations []openapi.OperationSite `json:"declarations,omitempty"`
}

type impactWatch struct {
	Service   string `json:"service"`
	Operation string `json:"operation"`
	SpecPath  string `json:"spec_path,omitempty"`
}

type impactQuery struct {
	file string
	line int
}

func (q impactQuery) matches(location string) bool {
	file, line := routeLocation(location)
	return q.file == file && (q.line == 0 || q.line == line)
}

func validImpactFile(file string) bool {
	return watchPath(file) && !slices.Contains(strings.Split(file, "/"), ".git") && safeContextHit(contextHit{Producer: "local", SpecPath: file})
}

func (p *localProject) Impact(ctx context.Context, file string, line, limit, offset int) (any, error) {
	if !validImpactFile(file) || line < 0 || offset < 0 {
		return nil, errors.New("use a project-relative file path and an optional one-based line")
	}
	result := impactReport{Commit: p.head, Scope: "working_tree", Results: []*impactHit{}, Unknowns: []string{"Direct static evidence only. Indirect calls, external consumers and live traffic are unknown."}}
	if p.head != "" {
		result.Scope = "commit"
	} else {
		result.Unknowns = append(result.Unknowns, "Includes untracked source. Watches and reviews compare tracked files only.")
	}
	if limit <= 0 {
		limit = 5
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	index := p.impact
	if index == nil || p.head == "" {
		err := p.scanProject(ctx, func(tree fs.FS, found *discovery.AutoDetectResult) {
			index = buildImpactIndex(tree, found)
		})
		if err != nil {
			return nil, err
		}
		if p.head != "" {
			p.impact = index
		}
	}
	result.trace(index, impactQuery{file, line}, min(limit, 20), offset)
	return result, nil
}

func buildImpactIndex(tree fs.FS, found *discovery.AutoDetectResult) *impactIndex {
	idx := indexReviewCallers(found)
	hits := map[reviewOperation]*impactHit{}
	get := func(k reviewOperation) *impactHit {
		if hits[k] == nil {
			hits[k] = &impactHit{Service: k.service, Operation: k.key, Calls: []agentCall{}}
		}
		return hits[k]
	}
	matches := map[reviewOperation]domain.RouteMatch{}
	for _, m := range idx.matches {
		matches[reviewOperation{m.ServiceName, m.Route}] = m
	}
	var locations []string
	for _, routes := range idx.registrations {
		for _, loc := range routes {
			locations = append(locations, loc)
		}
	}
	spans := discovery.GoRouteSpans(tree, locations)
	for loc, span := range discovery.PythonRouteSpans(tree, locations) {
		spans[loc] = span
	}
	for service, routes := range idx.registrations {
		for route, loc := range routes {
			k := reviewOperation{service, route}
			if m, ok := matches[k]; ok && m.Location == loc {
				k.key = m.Operation
				get(k).linked = true
			}
			hit := get(k)
			reg := impactRegistration{Location: loc}
			if span, ok := spans[loc]; ok {
				reg.Handler = &span
			}
			hit.Registrations = append(hit.Registrations, reg)
		}
	}
	for k, deps := range idx.byOperation {
		hit := get(k)
		for _, dep := range deps {
			if dep.Consumer == "" || dep.Evidence == "" || !safeContextHit(contextHit{Producer: k.service, Consumer: dep.Consumer, Call: dep.Evidence}) {
				hit.Omitted++
				continue
			}
			hit.Calls = append(hit.Calls, agentCall{dep.Consumer, dep.Evidence})
		}
	}
	for _, spec := range found.Specs {
		valid := idx.unreadable[spec.RelPath] == nil
		var sites map[string][]openapi.OperationSite
		keys := idx.operations[spec.RelPath]
		if spec.Protocol == domain.ProtocolOpenAPI {
			sites = openapi.OperationSites(spec.Content)
			// Literal declarations from a rejected document are diagnostic
			// only. Never insert them into the scanner or the watch index.
			if !valid {
				for key := range sites {
					keys = append(keys, reviewOperation{spec.ServiceName, key})
				}
			}
		}
		for _, k := range keys {
			hit := get(k)
			decls := sites[k.key]
			hit.Specs = append(hit.Specs, impactSpec{spec.RelPath, valid, decls})
		}
	}
	if len(idx.unreadable) > 0 {
		joinInvalidRoutes(hits)
	}
	return &impactIndex{hits: hits, invalid: len(idx.unreadable) > 0}
}

// A rejected document cannot supply a verified route match. Join its
// literal clues only where the method and full path differ solely in
// parameter names and both the registration and the document are unique.
func joinInvalidRoutes(hits map[reviewOperation]*impactHit) {
	groups := map[reviewOperation][]reviewOperation{}
	for k := range hits {
		if !strings.Contains(k.key, " /") || !strings.Contains(k.key, "{") || strings.Contains(k.key, "{}") {
			continue
		}
		shape := reviewOperation{k.service, discovery.NamedRouteShape(k.key)}
		groups[shape] = append(groups[shape], k)
	}
	for _, keys := range groups {
		if len(keys) < 2 {
			continue
		}
		var target *impactHit
		specs, regs := 0, 0
		for _, k := range keys {
			h := hits[k]
			regs += len(h.Registrations)
			specs += len(h.Specs)
			if slices.ContainsFunc(h.Specs, func(s impactSpec) bool { return !s.Valid }) {
				target = h
			}
		}
		if target == nil {
			continue
		}
		for _, k := range keys {
			h := hits[k]
			if regs > 1 || specs > 1 {
				h.ambiguous = true
				continue
			}
			if h == target {
				continue
			}
			target.Registrations = append(target.Registrations, h.Registrations...)
			target.Calls = append(target.Calls, h.Calls...)
			target.Omitted += h.Omitted
			delete(hits, k)
		}
	}
}

// The requested file is a filter and is never opened directly. A shared
// handler may select several operations. Work on a copy for each query.
func (r *impactReport) trace(index *impactIndex, q impactQuery, limit, offset int) {
	filtered := false
	for _, entry := range index.hits {
		h := *entry
		for _, reg := range h.Registrations {
			if q.matches(reg.Location) {
				h.mark("registration")
			}
			if span := reg.Handler; span != nil && q.file == span.File && (q.line == 0 || q.line >= span.Start && q.line <= span.End) {
				h.mark("handler")
			}
		}
		for _, spec := range h.Specs {
			if spec.Path == q.file && (q.line == 0 || slices.ContainsFunc(spec.Declarations, func(site openapi.OperationSite) bool {
				return q.line == site.PathLine || site.MethodLine > 0 && q.line >= site.MethodLine && q.line <= site.LastLine
			})) {
				h.mark("contract")
			}
		}
		if slices.ContainsFunc(h.Calls, func(c agentCall) bool { return q.matches(c.Location) }) {
			h.mark("caller")
		}
		if len(h.MatchedBy) == 0 {
			continue
		}
		if !h.safe() {
			filtered = true
			continue
		}
		h.prepare(q)
		r.Results = append(r.Results, &h)
	}
	if filtered {
		r.Unknowns = append(r.Unknowns, "Some identifiers or paths were filtered.")
	}
	if slices.ContainsFunc(r.Results, func(h *impactHit) bool { return h.Omitted > 0 }) {
		r.Unknowns = append(r.Unknowns, "Some locations are omitted. Search tessera_context by operation to page through call sites.")
	}
	if index.invalid {
		r.Unknowns = append(r.Unknowns, "Some contracts failed validation. Literal declarations in those files are unverified.")
	}
	r.finish(limit, offset)
}

func (h *impactHit) mark(kind string) {
	if !slices.Contains(h.MatchedBy, kind) {
		h.MatchedBy = append(h.MatchedBy, kind)
	}
}

func (h *impactHit) safe() bool {
	row := contextHit{Producer: h.Service, Operation: h.Operation}
	if !safeContextHit(row) {
		return false
	}
	for _, reg := range h.Registrations {
		row.Registration = reg.Location
		if reg.Handler != nil {
			row.Handler, row.ServiceRoot = reg.Handler.Name, reg.Handler.File
		}
		if !safeContextHit(row) {
			return false
		}
	}
	for _, spec := range h.Specs {
		row.SpecPath = spec.Path
		if !safeContextHit(row) {
			return false
		}
	}
	return true
}

func (h *impactHit) prepare(q impactQuery) {
	h.Registrations = slices.Clone(h.Registrations)
	h.Specs = slices.Clone(h.Specs)
	slices.Sort(h.MatchedBy)
	slices.SortFunc(h.Registrations, func(a, b impactRegistration) int { return strings.Compare(a.Location, b.Location) })
	slices.SortFunc(h.Specs, func(a, b impactSpec) int { return strings.Compare(a.Path, b.Path) })
	h.Calls = sampleCalls(slices.Clone(h.Calls), q)
	watch := impactWatch{Service: h.Service, Operation: h.Operation}
	switch {
	case slices.ContainsFunc(h.Specs, func(s impactSpec) bool { return len(s.Declarations) > 1 }):
		h.Contract = "conflict"
	case h.ambiguous || len(h.Specs) > 1 || len(h.Registrations) > 1:
		h.Contract = "ambiguous"
	case len(h.Specs) == 1 && !h.Specs[0].Valid:
		h.Contract = "invalid"
	case len(h.Specs) == 1 && len(h.Registrations) > 0 && !h.linked:
		h.Contract = "ambiguous"
	case len(h.Specs) == 1:
		watch.SpecPath = h.Specs[0].Path
		if len(h.Registrations) > 0 {
			h.Contract = "matched"
		} else {
			h.Contract = "spec_only"
		}
	case len(h.Registrations) > 0:
		h.Contract = "source_only"
	default:
		h.Contract = "unknown"
	}
	if (h.Contract == "matched" || h.Contract == "spec_only" || h.Contract == "source_only") && !strings.Contains(h.Operation, "*") {
		h.Watch = &watch
	}
	const capSites = 5
	trim := func(n int) int {
		h.Omitted += max(n-capSites, 0)
		return min(n, capSites)
	}
	h.Calls = h.Calls[:trim(len(h.Calls))]
	h.Registrations = h.Registrations[:trim(len(h.Registrations))]
	h.Specs = h.Specs[:trim(len(h.Specs))]
	for i := range h.Specs {
		d := h.Specs[i].Declarations
		h.Specs[i].Declarations = d[:trim(len(d))]
	}
}

func (r *impactReport) finish(limit, offset int) {
	rank := func(h *impactHit) int {
		switch h.Contract {
		case "conflict":
			return 3
		case "invalid", "ambiguous":
			return 2
		}
		if len(h.Calls) > 0 {
			return 1
		}
		return 0
	}
	slices.SortFunc(r.Results, func(a, b *impactHit) int {
		return cmp.Or(cmp.Compare(rank(b), rank(a)), strings.Compare(a.Service, b.Service), strings.Compare(a.Operation, b.Operation))
	})
	r.Total = len(r.Results)
	r.Status = "located"
	r.NextAction = "Inspect the cited source and test the operation. When present, pass watch_arguments to tessera_watch for a tracked comparison."
	switch {
	case r.Total == 0:
		r.Status = "unresolved"
		r.NextAction = "No direct operation at this location. Try the file without line or search with tessera_context. Absence of evidence cannot establish safety."
	case r.Results[0].Contract == "conflict":
		r.Status = "conflict"
		r.NextAction = "Compare repeated path or method declarations against the handler and callers. Reconcile the contract and rerun before relying on a watch."
	case rank(r.Results[0]) == 2:
		r.Status = "incomplete"
		r.NextAction = "Verify contract ownership and validation before attributing callers to a specific interface."
	}
	r.Results, r.NextOffset = reviewPage(r.Results, limit, offset)
	if len(r.Results) == 0 && r.Total > 0 {
		r.NextAction = "Retry with a smaller offset or omit offset."
	}
}
