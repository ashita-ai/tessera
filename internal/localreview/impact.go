package localreview

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// Only immutable, pinned projects reuse an impact index. Hold coordinates
// and identifiers, never the source tree, documents or parser diagnostics.
type impactIndex struct {
	hits    map[reviewOperation]*ImpactHit
	invalid bool
}

type ImpactReport struct {
	Scope        string              `json:"scope"`
	Commit       string              `json:"commit,omitempty"`
	Status       string              `json:"status"`
	Total        int                 `json:"total_matches"`
	NextOffset   int                 `json:"next_offset,omitempty"`
	ServerStatus *ServerLookupStatus `json:"server_status,omitempty"`
	Results      []*ImpactHit        `json:"results"`
	Unknowns     []string            `json:"unknowns"`
	NextAction   string              `json:"next_action"`
}

// A write may be to local state. Never infer that the key reaches the
// response, that a particular caller reads it or that a change will break.
type HandlerWrite struct {
	Line  int    `json:"line"`
	Key   string `json:"key"`
	Named bool   `json:"named_in_success_response"`
	Open  bool   `json:"allows_additional_properties"`
}

type ImpactHit struct {
	writes          map[int]HandlerWrite
	Write           *HandlerWrite `json:"handler_write,omitempty"`
	linked          bool
	ambiguous       bool
	Service         string               `json:"service"`
	Operation       string               `json:"operation"`
	MatchedBy       []string             `json:"matched_by"`
	Contract        string               `json:"contract_state"`
	Registrations   []ImpactRegistration `json:"registrations,omitempty"`
	Specs           []ImpactSpec         `json:"contracts,omitempty"`
	Calls           []AgentCall          `json:"call_sites"`
	ServerConsumers []ServerConsumer     `json:"server_consumers,omitempty"`
	Omitted         int                  `json:"omitted_sites,omitempty"`
	Watch           *WatchArguments      `json:"watch_arguments,omitempty"`
}

type ImpactRegistration struct {
	Location string                 `json:"location"`
	Handler  *discovery.HandlerSpan `json:"handler,omitempty"`
}

type OperationRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type ImpactSpec struct {
	Definition   *OperationRange         `json:"definition,omitempty"`
	Path         string                  `json:"path"`
	Valid        bool                    `json:"valid"`
	Declarations []openapi.OperationSite `json:"declarations,omitempty"`
}

type WatchArguments struct {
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
	return watchPath(file) && !slices.Contains(strings.Split(file, "/"), ".git") && safeContextHit(ContextHit{Producer: "local", SpecPath: file})
}

func (p *Project) Impact(ctx context.Context, file string, line, limit, offset int) (any, error) {
	return p.impactAt(ctx, p.head, file, line, limit, offset)
}

func (p *Project) impactAt(ctx context.Context, targetCommit, file string, line, limit, offset int) (ImpactReport, error) {
	if !validImpactFile(file) || line < 0 || offset < 0 {
		return ImpactReport{}, errors.New("use a project-relative file path and an optional one-based line")
	}
	result := ImpactReport{Commit: targetCommit, Scope: "working_tree", Results: []*ImpactHit{}, Unknowns: []string{"Direct static evidence only. Indirect calls, external consumers and live traffic are unknown."}}
	if p.workspace != nil {
		result.Scope = "workspace"
		result.Unknowns = append(result.Unknowns, workspaceScopeNote)
	} else if p.SourceOnly() {
		result.Unknowns = append(result.Unknowns, directoryScopeNote)
	} else if targetCommit != "" {
		result.Scope = "commit"
	} else {
		result.Unknowns = append(result.Unknowns, "Includes untracked source. Watches and reviews compare tracked files only.")
	}
	if limit <= 0 {
		limit = 5
	}
	if err := ctx.Err(); err != nil {
		return ImpactReport{}, err
	}
	var index *impactIndex
	if targetCommit != "" && targetCommit == p.head && p.impact != nil {
		index = p.impact
	}
	if index == nil {
		err := p.scanAt(ctx, targetCommit, func(tree fs.FS, found *discovery.AutoDetectResult) {
			index = buildImpactIndex(tree, found)
		})
		if err != nil {
			return ImpactReport{}, err
		}
		if targetCommit != "" && targetCommit == p.head {
			p.impact = index
		}
	}
	result.trace(index, impactQuery{file, line}, min(limit, 20), offset)
	if p.server != nil && len(result.Results) > 0 {
		result.enrichServerConsumers(ctx, p.server)
	}
	if p.SourceOnly() {
		for _, hit := range result.Results {
			hit.Watch = nil
		}
	} else if slices.ContainsFunc(result.Results, func(h *ImpactHit) bool { return h.Watch != nil }) && result.Status == "located" {
		result.NextAction += " When present, pass watch_arguments to tessera_watch for a tracked comparison."
	}
	return result, nil
}

func buildImpactIndex(tree fs.FS, found *discovery.AutoDetectResult) *impactIndex {
	hits := map[reviewOperation]*ImpactHit{}
	get := func(k reviewOperation) *ImpactHit {
		if hits[k] == nil {
			hits[k] = &ImpactHit{Service: k.service, Operation: k.key, Calls: []AgentCall{}}
		}
		return hits[k]
	}
	matches := map[reviewOperation]domain.RouteMatch{}
	for _, m := range found.RouteMatches {
		matches[reviewOperation{m.ServiceName, m.Route}] = m
	}
	var locations []string
	for _, routes := range found.RouteLocations {
		for _, loc := range routes {
			locations = append(locations, loc)
		}
	}
	spans := discovery.GoRouteSpans(tree, locations)
	python := map[string][]discovery.HandlerSpan{}
	for loc, span := range discovery.PythonRouteSpans(tree, locations) {
		spans[loc] = span
		python[span.File] = append(python[span.File], span)
	}
	for service, routes := range found.RouteLocations {
		for route, loc := range routes {
			k := reviewOperation{service, route}
			if m, ok := matches[k]; ok && m.Location == loc {
				k.key = m.Operation
				get(k).linked = true
			}
			hit := get(k)
			reg := ImpactRegistration{Location: loc}
			if span, ok := spans[loc]; ok {
				reg.Handler = &span
			}
			hit.Registrations = append(hit.Registrations, reg)
		}
	}
	for _, dep := range found.SourceCalls() {
		k := reviewOperation{dep.Producer, dep.OperationKey}
		hit := get(k)
		if dep.Consumer == "" || dep.Evidence == "" || !safeContextHit(ContextHit{Producer: k.service, Consumer: dep.Consumer, Call: dep.Evidence}) {
			hit.Omitted++
			continue
		}
		call := AgentCall{Provenance: ProvenanceLocalStatic, Consumer: dep.Consumer, Location: dep.Evidence}
		if read, ok := found.ResponseReads[dep.Evidence]; ok && dep.Source == "code:http" {
			call.Read = read
		}
		hit.Calls = append(hit.Calls, call)
	}
	index := &impactIndex{hits: hits}
	reg := newEngineRegistry()
	protos := map[string]map[string]grpcengine.OperationSite{}
	writes := map[string]map[int]string{}
	for _, spec := range found.Specs {
		keys, responses, err := reviewOperations(reg, spec, len(python) > 0)
		index.invalid = index.invalid || err != nil
		var sites map[string][]openapi.OperationSite
		var fields map[string]graphqlengine.OperationSite
		switch spec.Protocol {
		case domain.ProtocolOpenAPI:
			sites = openapi.OperationSites(spec.Content)
			// Literal declarations from a rejected document are diagnostic
			// only. Never insert them into the scanner or the watch index.
			if err != nil {
				for key := range sites {
					keys = append(keys, reviewOperation{spec.ServiceName, key})
				}
			}
		case domain.ProtocolGRPC:
			if _, ok := protos[spec.RelPath]; !ok && err == nil {
				protos[spec.RelPath] = physicalRPCs(tree, spec.RelPath)
			}
		case domain.ProtocolGraphQL:
			if err == nil {
				fields = graphqlengine.OperationSites(spec.Content)
			}
		}
		for _, k := range keys {
			hit := get(k)
			contract := ImpactSpec{Path: spec.RelPath, Valid: err == nil, Declarations: sites[k.key]}
			if site, ok := protos[spec.RelPath][k.key]; ok {
				contract.Definition = &OperationRange{site.Start, site.End}
			} else if field, ok := fields[k.key]; ok {
				contract.Definition = &OperationRange{field.Start, field.End}
			}
			if shape := responses[k.key]; shape.Fields != nil && hit.linked && len(hit.Registrations) == 1 {
				if span := hit.Registrations[0].Handler; span != nil && len(python[span.File]) > 0 {
					if _, ok := writes[span.File]; !ok {
						writes[span.File] = discovery.PythonKeyWrites(tree, span.File, python[span.File])
					}
					hit.indexWrites(*span, writes[span.File], shape)
				}
			}
			hit.Specs = append(hit.Specs, contract)
		}
	}
	if index.invalid {
		joinInvalidRoutes(hits)
	}
	return index
}

// Only keep the comparison for each supported assignment. The full schema
// and dictionaries in unrelated handlers stay out of the cached index.
func (h *ImpactHit) indexWrites(span discovery.HandlerSpan, writes map[int]string, shape openapi.ResponseKeySet) {
	for line, key := range writes {
		if line < span.Start || line > span.End {
			continue
		}
		if h.writes == nil {
			h.writes = map[int]HandlerWrite{}
		}
		h.writes[line] = HandlerWrite{Line: line, Key: key, Named: shape.Fields[key], Open: shape.Open}
	}
}

// Compiled projections reformat a multi-service proto and remove sibling
// declarations. Only the original file has usable physical line numbers.
func physicalRPCs(tree fs.FS, path string) map[string]grpcengine.OperationSite {
	if !validImpactFile(path) || !strings.HasSuffix(path, ".proto") {
		return nil
	}
	f, err := tree.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, grpcengine.MaxBundleBytes+1))
	if err != nil || len(raw) > grpcengine.MaxBundleBytes {
		return nil
	}
	return grpcengine.OperationSites(string(raw))
}

func (s ImpactSpec) contains(line int) bool {
	if line == 0 {
		return true
	}
	if d := s.Definition; d != nil && line >= d.Start && line <= d.End {
		return true
	}
	return slices.ContainsFunc(s.Declarations, func(site openapi.OperationSite) bool {
		return line == site.PathLine || site.MethodLine > 0 && line >= site.MethodLine && line <= site.LastLine
	})
}

// A rejected document cannot supply a verified route match. Join its
// literal clues only where the method and full path differ solely in
// parameter names and both the registration and the document are unique.
func joinInvalidRoutes(hits map[reviewOperation]*ImpactHit) {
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
		var target *ImpactHit
		specs, regs := 0, 0
		for _, k := range keys {
			h := hits[k]
			regs += len(h.Registrations)
			specs += len(h.Specs)
			if slices.ContainsFunc(h.Specs, func(s ImpactSpec) bool { return !s.Valid }) {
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
func (r *ImpactReport) trace(index *impactIndex, q impactQuery, limit, offset int) {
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
			if spec.Path == q.file && spec.contains(q.line) {
				h.mark("contract")
			}
		}
		for _, call := range h.Calls {
			if q.matches(call.Location) {
				h.mark("caller")
			}
			if q.line > 0 && call.readMatches(q) {
				h.mark("response_read")
			}
		}
		if len(h.MatchedBy) == 0 {
			continue
		}
		if !h.safe() {
			filtered = true
			continue
		}
		h.prepare(q)
		if write, ok := h.writes[q.line]; ok && h.Contract == "matched" && slices.Contains(h.MatchedBy, "handler") {
			h.Write = &write
		}
		r.Results = append(r.Results, &h)
	}
	if filtered {
		r.Unknowns = append(r.Unknowns, "Some identifiers or paths were filtered.")
	}
	if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return h.Omitted > 0 }) {
		r.Unknowns = append(r.Unknowns, "Some locations are omitted. Search tessera_context by operation to page through call sites.")
	}
	if index.invalid {
		r.Unknowns = append(r.Unknowns, "Some contracts failed validation. Literal declarations in those files are unverified.")
	}
	r.finish(limit, offset)
	if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool {
		return slices.ContainsFunc(h.Calls, func(c AgentCall) bool { return c.Read.Location != "" })
	}) {
		r.Unknowns = append(r.Unknowns, "A possible JSON property read is a source hint. The response status, actual execution and handling of missing data are unknown.")
		if r.Status == "located" && len(r.Results) == 1 && slices.Contains(r.Results[0].MatchedBy, "response_read") {
			r.NextAction = "Test the caller with the property present, absent and null. Check the actual response status before relying on the result."
		}
	}
	if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return h.Write != nil }) {
		r.Unknowns = append(r.Unknowns, "A dictionary assignment does not prove the key is returned or read. Response names cover explicit top-level properties in supported JSON successes.")
		if r.Status == "located" && slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return h.Write != nil && !h.Write.Named }) {
			r.NextAction = "Check whether the assigned key reaches the response. If so, test callers with the key present, absent and null. A spec watch alone cannot track an unnamed key."
		}
	}
}

func (h *ImpactHit) mark(kind string) {
	if !slices.Contains(h.MatchedBy, kind) {
		h.MatchedBy = append(h.MatchedBy, kind)
	}
}

func (h *ImpactHit) safe() bool {
	row := ContextHit{Producer: h.Service, Operation: h.Operation}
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

func (h *ImpactHit) prepare(q impactQuery) {
	h.Registrations = slices.Clone(h.Registrations)
	h.Specs = slices.Clone(h.Specs)
	slices.Sort(h.MatchedBy)
	slices.SortFunc(h.Registrations, func(a, b ImpactRegistration) int { return strings.Compare(a.Location, b.Location) })
	slices.SortFunc(h.Specs, func(a, b ImpactSpec) int { return strings.Compare(a.Path, b.Path) })
	h.Calls = sampleCalls(slices.Clone(h.Calls), q)
	watch := WatchArguments{Service: h.Service, Operation: h.Operation}
	switch {
	case slices.ContainsFunc(h.Specs, func(s ImpactSpec) bool { return len(s.Declarations) > 1 }):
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

func (r *ImpactReport) finish(limit, offset int) {
	rank := func(h *ImpactHit) int {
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
	slices.SortFunc(r.Results, func(a, b *ImpactHit) int {
		return cmp.Or(cmp.Compare(rank(b), rank(a)), strings.Compare(a.Service, b.Service), strings.Compare(a.Operation, b.Operation))
	})
	r.Total = len(r.Results)
	r.Status = "located"
	r.NextAction = "Inspect the cited source and test the operation."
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

func (r *ImpactReport) enrichServerConsumers(ctx context.Context, cfg *ServerConfig) {
	producers := make([]string, 0, len(r.Results))
	for _, hit := range r.Results {
		if hit.Service != "" {
			producers = append(producers, hit.Service)
		}
	}
	if len(producers) == 0 {
		return
	}
	byProducer, status := lookupServerConsumers(ctx, cfg, producers)
	r.ServerStatus = status
	if status.Status == "ok" && status.ProducersMatched > 0 && len(r.Unknowns) > 0 {
		r.Unknowns[0] = "Direct local static evidence enriched with read-only Tessera server dependencies. Unregistered services, uninstrumented traffic and undeclared field reads may still be missing."
	}
	for _, g := range status.Gaps {
		r.Unknowns = appendUnique(r.Unknowns, g)
	}
	const capSites = 5
	for _, hit := range r.Results {
		list := byProducer[hit.Service]
		if len(list) == 0 {
			continue
		}
		var matched []ServerConsumer
		for _, sc := range list {
			ok, _, unmatchedWildcard := serverConsumerMatchesOp(sc, hit.Operation)
			if ok {
				matched = append(matched, sc)
			} else if unmatchedWildcard {
				r.Unknowns = appendUnique(r.Unknowns, serverWildcardUnknownNote)
			}
		}
		if len(matched) == 0 {
			continue
		}
		slices.SortFunc(matched, compareServerConsumers)
		matched = compactServerConsumers(matched)
		if len(matched) > capSites {
			hit.Omitted += len(matched) - capSites
			matched = matched[:capSites]
		}
		hit.ServerConsumers = matched
	}
}
