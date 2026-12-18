package localreview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/wireuse"
)

// Only immutable, pinned projects reuse an impact index. Hold coordinates
// and identifiers, never the source tree, documents or parser diagnostics.
type impactIndex struct {
	statusWrites  map[string][]discovery.HTTPStatusWrite
	components    openapi.ComponentIndex
	dynamic       map[string]*DynamicPath
	hits          map[reviewOperation]*ImpactHit
	wireDefs      map[string][]wireDefHit
	wireTruncated bool
	invalid       bool
}

type ImpactReport struct {
	// Preflight correlates findings before the display limit. Keep these
	// transient references out of the serialized result.
	allMatches   []*ImpactHit
	SQL          *SQLDefinitions     `json:"sql_definitions,omitempty"`
	DynamicPath  *DynamicPath        `json:"dynamic_path,omitempty"`
	QueryTracked *bool               `json:"query_tracked,omitempty"`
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
	HandlerDecode   *wireuse.HandlerDecode  `json:"handler_decode,omitempty"`
	HTTPResult      *HTTPResultTrace        `json:"http_result,omitempty"`
	SDKRequests     *SDKRequests            `json:"possible_sdk_requests,omitempty"`
	Payload         *discovery.QueuePayload `json:"queue_payload,omitempty"`
	PayloadField    *discovery.QueueField   `json:"payload_field,omitempty"`
	SDK             *SDKSurface             `json:"generated_sdk,omitempty"`
	readFields      map[string]bool
	goKeys          []discovery.GoResponseKey
	ResponseKeys    []discovery.GoResponseKey `json:"response_keys,omitempty"`
	OmittedKeys     int                       `json:"omitted_response_keys,omitempty"`
	writes          map[int]HandlerWrite
	Write           *HandlerWrite   `json:"handler_write,omitempty"`
	Collector       *CollectorHints `json:"possible_otlp_exports,omitempty"`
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
	ServerOmitted   int                  `json:"omitted_server_dependencies,omitempty"`
	Omitted         int                  `json:"omitted_sites,omitempty"`
	Watch           *WatchArguments      `json:"watch_arguments,omitempty"`
}

type ImpactRegistration struct {
	Constants     []string               `json:"route_constants,omitempty"`
	PathChecks    []discovery.PathCheck  `json:"path_checks,omitempty"`
	OmittedChecks int                    `json:"omitted_checks,omitempty"`
	Location      string                 `json:"location"`
	Handler       *discovery.HandlerSpan `json:"handler,omitempty"`
}

type OperationRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type ImpactSpec struct {
	fields         openapi.OperationKeySets
	SiblingLines   []int                   `json:"sibling_lines,omitempty"`
	ReferenceLines []int                   `json:"reference_lines,omitempty"`
	Issue          *DocumentIssue          `json:"document_issue,omitempty"`
	Definition     *OperationRange         `json:"definition,omitempty"`
	Path           string                  `json:"path"`
	Valid          bool                    `json:"valid"`
	Declarations   []openapi.OperationSite `json:"declarations,omitempty"`
	typeRanges     []OperationRange
}

// WatchArguments can be passed directly to tessera_watch. Only a listed
// history commit can select a revision. Assertions never select one.
type WatchArguments struct {
	ExpectedBase     string `json:"expected_base,omitempty"`
	ExpectedHead     string `json:"expected_head,omitempty"`
	Commit           string `json:"commit,omitempty"`
	ControlOperation string `json:"control_operation,omitempty"`
	Service          string `json:"service"`
	Operation        string `json:"operation"`
	SpecPath         string `json:"spec_path,omitempty"`
}

// Copy before attaching session-specific arguments. Another page can use
// the same scan through either history or an explicitly configured range.
func (w *WatchArguments) forComparison(base, head, commit string) *WatchArguments {
	if w == nil {
		return nil
	}
	args := *w
	args.ExpectedBase, args.Commit = base, commit
	if commit == "" {
		args.ExpectedHead = cmp.Or(head, "working_tree")
	}
	return &args
}

func scopeFindingWatches(findings []BriefFinding, base, head, commit string) {
	for i := range findings {
		findings[i].Watch = findings[i].Watch.forComparison(base, head, commit)
	}
}

type impactQuery struct {
	file string
	line int
}

func (q impactQuery) matches(location string) bool {
	file, line := routeLocation(location)
	return q.file == file && (q.line == 0 || q.line == line)
}

func (q impactQuery) matchesRequest(r discovery.RequestHint) bool {
	return q.matches(r.Request) || r.Invocation != "" && q.matches(r.Invocation)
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
	reports, err := p.impactMany(ctx, targetCommit, []impactQuery{{file, line}}, limit, offset, p.server)
	if err != nil {
		return ImpactReport{}, err
	}
	return reports[0], nil
}

func (p *Project) operationIndex(ctx context.Context, targetCommit string, queries []impactQuery) (*impactIndex, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.pinnedTarget(targetCommit) {
		if p.impact != nil {
			return p.impact, nil
		}
		indexes, err := p.scanIndexes(ctx, queries)
		return indexes.impact, err
	}
	var index *impactIndex
	err := p.scanAt(ctx, targetCommit, func(tree fs.FS, found *discovery.AutoDetectResult) {
		index = buildImpactIndex(tree, found, queries)
	})
	return index, err
}

// impactMany shares discovery and the optional server lookup only within
// this request. Files in a working directory can change between calls.
func (p *Project) impactMany(ctx context.Context, targetCommit string, queries []impactQuery, limit, offset int, server *ServerConfig) ([]ImpactReport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 5
	}
	sql, err := p.sqlDefinitions(ctx, targetCommit, queries, min(limit, 20), offset)
	if err != nil {
		return nil, err
	}
	index, err := p.operationIndex(ctx, targetCommit, queries)
	if err != nil {
		return nil, err
	}
	reports := make([]ImpactReport, len(queries))
	var files, producers []string
	for i, q := range queries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r := &reports[i]
		*r = p.impactScope(targetCommit)
		r.trace(index, q, min(limit, 20), offset)
		if sql != nil && sql[i] != nil {
			r.SQL = sql[i]
			r.Unknowns = append(r.Unknowns, sqlLimitations)
			if r.Status == "unresolved" {
				r.Status = "needs_review"
				r.NextAction = "Pass sql_definitions.results[].context_arguments to tessera_context to find candidate SQL readers and writers."
				if targetCommit != p.head {
					r.NextAction = "Restart local MCP with --head at the returned commit before passing context_arguments to tessera_context."
				}
			}
		}
		if (r.Total > 0 || r.DynamicPath != nil || r.SQL != nil) && !p.SourceOnly() && targetCommit == "" && !slices.Contains(files, q.file) {
			files = append(files, q.file)
		}
		for _, hit := range r.Results {
			if p.SourceOnly() {
				hit.Watch = nil
			}
			if hit.Service != "" {
				producers = append(producers, hit.Service)
			}
		}
		if r.Status == "located" && slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return h.Watch != nil }) {
			r.NextAction += " When present, pass watch_arguments to tessera_watch for a tracked comparison."
		}
	}
	if len(files) > 0 {
		// A local trace can discover an untracked caller that the Git
		// comparison cannot see. Match paths literally, including spaces.
		args := append([]string{"--literal-pathspecs", "ls-files", "--cached", "-z", "--"}, files...)
		out, err := reviewGitCommand(ctx, p.dir, args...).Output()
		trackedFiles := strings.Split(string(out), "\x00")
		for i, q := range queries {
			r := &reports[i]
			if r.Total == 0 && r.DynamicPath == nil && r.SQL == nil {
				continue
			}
			if err != nil {
				r.Unknowns = append(r.Unknowns, "Could not check whether Git tracks the queried file.")
				continue
			}
			tracked := slices.Contains(trackedFiles, q.file)
			r.QueryTracked = &tracked
			if !tracked {
				r.Unknowns = append(r.Unknowns, "Git does not track the queried file. Its current contents are excluded from review and watches.")
			}
		}
	}
	if server != nil && len(producers) > 0 {
		ops := map[reviewOperation]bool{}
		for _, report := range reports {
			for _, hit := range report.Results {
				ops[reviewOperation{hit.Service, hit.Operation}] = true
			}
		}
		byProducer, status := lookupServerConsumers(ctx, server, producers, serverSelection{operations: ops})
		for i := range reports {
			if len(reports[i].Results) > 0 {
				reports[i].enrichServerConsumers(byProducer, status, 5)
			}
		}
	}
	return reports, ctx.Err()
}

func (p *Project) impactScope(targetCommit string) ImpactReport {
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
	return result
}

func buildImpactIndex(tree fs.FS, found *discovery.AutoDetectResult, queries []impactQuery) *impactIndex {
	exports := collectorHints(found)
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
	spans, pySpans, statuses := discovery.RouteStatusWrites(tree, locations)
	python := map[string][]discovery.HandlerSpan{}
	for loc, span := range pySpans {
		spans[loc] = span
		python[span.File] = append(python[span.File], span)
	}
	for loc, span := range discovery.JavaRouteSpans(tree, locations) {
		spans[loc] = span
	}
	for loc, span := range found.InheritedHandlers {
		spans[loc] = span
	}
	for loc, span := range discovery.JSRouteSpans(tree, locations) {
		spans[loc] = span
	}
	rust, checks := discovery.RustRouteEvidence(tree, found.RouteLocations)
	for loc, span := range rust {
		spans[loc] = span
	}
	for service, routes := range found.RouteLocations {
		for route, loc := range routes {
			k := reviewOperation{service, route}
			if m, ok := matches[k]; ok && m.Location == loc {
				k.key = m.Operation
				get(k).linked = true
			}
			hit := get(k)
			hit.Collector = exports[reviewOperation{service, route}]
			hit.attachPayload(found.QueuePayload(service, route))
			if sites := found.SDKRequests[service][route]; len(sites) > 0 {
				hit.SDKRequests = appendRequests(hit.SDKRequests, service, sites)
			}
			hit.goKeys = append(hit.goKeys, found.GoResponseKeys(service, route)...)
			reg := ImpactRegistration{Location: loc, PathChecks: checks[loc], Constants: found.RouteConstants[loc][route]}
			if span, ok := spans[loc]; ok {
				reg.Handler = &span
			}
			hit.Registrations = append(hit.Registrations, reg)
		}
	}
	for opKey, gSpans := range discovery.GRPCRouteSpans(tree, found.Specs, found.Services) {
		k := reviewOperation{opKey.Service, opKey.Operation}
		hit := get(k)
		hit.linked = true
		for _, gs := range gSpans {
			span := gs.Handler
			hit.Registrations = append(hit.Registrations, ImpactRegistration{Location: gs.Location, Handler: &span})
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
		if dep.Source == "code:queue" {
			call.Decoder = decoderAt(found.QueueDecoders[dep.Evidence])
		}
		if dep.Source == "code:http" {
			call.URLLine = found.URLLines[dep.Evidence]
			call.addClientCalls(found.ClientCalls[dep.Evidence])
			call.requestBody = found.RequestBodies[dep.Evidence]
			call.addReads(found.ResponseReads[dep.Evidence])
		}
		hit.Calls = append(hit.Calls, call)
	}
	index := &impactIndex{statusWrites: statuses, hits: hits, dynamic: dynamicPaths(found)}
	var components openapi.ComponentBuilder
	for _, file := range slices.Sorted(maps.Keys(found.ComponentFragments)) {
		components.AddFragment(file, found.ComponentFragments[file])
	}
	docs := map[string]map[string][]openapi.OperationSite{}
	reg := newEngineRegistry()
	protos := map[string]protoFileSites{}
	writes := map[string]map[int]string{}
	for _, spec := range found.Specs {
		keys, responses, err := reviewOperations(reg, spec, true)
		index.invalid = index.invalid || err != nil
		var sites map[string][]openapi.OperationSite
		var issue *DocumentIssue
		var fields map[string]graphqlengine.OperationSite
		switch spec.Protocol {
		case domain.ProtocolOpenAPI:
			var ok bool
			if sites, ok = docs[spec.RelPath]; !ok {
				sites = components.AddDocument(spec.RelPath, spec.Content)
				docs[spec.RelPath] = sites
			}
			// Literal declarations from a rejected document are diagnostic
			// only. Never insert them into the scanner or the watch index.
			if err != nil {
				issue = openAPIIssue(spec.Content, err)
				for key := range sites {
					keys = append(keys, reviewOperation{spec.ServiceName, key})
				}
			}
		case domain.ProtocolGRPC:
			if _, ok := protos[spec.RelPath]; !ok && err == nil {
				protos[spec.RelPath] = physicalProtoSites(tree, spec.RelPath)
			}
		case domain.ProtocolGraphQL:
			if err == nil {
				fields = graphqlengine.OperationSites(spec.Content)
			}
		}
		for _, k := range keys {
			hit := get(k)
			contract := ImpactSpec{fields: responses[k.key], Path: spec.RelPath, Valid: err == nil, Declarations: sites[k.key], Issue: issue}
			if ps, ok := protos[spec.RelPath]; ok {
				if site, ok := ps.ops[k.key]; ok {
					contract.Definition = &OperationRange{site.Start, site.End}
				}
				if tr := ps.typeByOp[k.key]; len(tr) > 0 {
					contract.typeRanges = tr
				}
			}
			if contract.Definition == nil {
				if field, ok := fields[k.key]; ok {
					contract.Definition = &OperationRange{field.Start, field.End}
				}
			}
			if shape := responses[k.key].Response; shape.Fields != nil && hit.linked && len(hit.Registrations) == 1 {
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
	index.components = components.Index()
	if index.invalid {
		joinInvalidRoutes(hits)
	}
	for k, hit := range hits {
		if len(hit.Specs) == 1 && hit.Specs[0].Valid {
			hit.SDK = matchingSDK(found, k)
		}
	}
	index.wireDefs, index.wireTruncated = indexGoWireDefs(tree, hits)
	if index.wireTruncated {
		checked := map[string]bool{}
		for _, q := range queries {
			if checked[q.file] || !isWireImpactGoFile(q.file) || len(index.wireDefs[q.file]) > 0 {
				continue
			}
			checked[q.file] = true
			targeted := indexGoWireDefsForFile(tree, hits, q.file)
			if len(targeted[q.file]) > 0 {
				if index.wireDefs == nil {
					index.wireDefs = map[string][]wireDefHit{}
				}
				index.wireDefs[q.file] = targeted[q.file]
			}
		}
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

type protoFileSites struct {
	ops      map[string]grpcengine.OperationSite
	typeByOp map[string][]OperationRange
}

// Compiled projections reformat a multi-service proto and remove sibling
// declarations. Only the original file has usable physical line numbers.
func physicalProtoSites(tree fs.FS, path string) protoFileSites {
	if !validImpactFile(path) || !strings.HasSuffix(path, ".proto") {
		return protoFileSites{}
	}
	f, err := tree.Open(path)
	if err != nil {
		return protoFileSites{}
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, grpcengine.MaxBundleBytes+1))
	if err != nil || len(raw) > grpcengine.MaxBundleBytes {
		return protoFileSites{}
	}
	ops, types := grpcengine.OperationSitesWithTypes(string(raw))
	typeByOp := map[string][]OperationRange{}
	for _, ts := range types {
		r := OperationRange{Start: ts.Start, End: ts.End}
		for _, op := range ts.Operations {
			typeByOp[op] = append(typeByOp[op], r)
		}
	}
	return protoFileSites{ops: ops, typeByOp: typeByOp}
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

func (s ImpactSpec) matchType(line int) (OperationRange, bool) {
	if line <= 0 || len(s.typeRanges) == 0 {
		return OperationRange{}, false
	}
	var best OperationRange
	found := false
	for _, r := range s.typeRanges {
		if line >= r.Start && line <= r.End {
			if !found || (r.End-r.Start) < (best.End-best.Start) {
				best = r
				found = true
			}
		}
	}
	return best, found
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
	uses := index.components.Uses(q.file, q.line)
	for _, entry := range index.hits {
		h := *entry
		if h.Collector != nil {
			if slices.ContainsFunc(h.Collector.Sites, q.collectorSite) {
				h.mark("possible_otlp_export")
			}
			h.Collector = h.Collector.sample(q.collectorSite)
		}
		h.matchPayload(q)
		if h.SDKRequests != nil && slices.ContainsFunc(h.SDKRequests.Sites, q.sdkSite) {
			h.mark("possible_sdk_request")
		}
		if h.SDK != nil && slices.ContainsFunc(h.SDK.Methods, func(m discovery.SDKMethod) bool { return q.matches(m.Definition) || q.matches(m.Serializer) }) {
			h.mark("generated_sdk")
		}
		for _, reg := range h.Registrations {
			if slices.ContainsFunc(reg.Constants, q.matches) {
				h.mark("route_constant")
			}
			if q.matches(reg.Location) {
				h.mark("registration")
			}
			for _, check := range reg.PathChecks {
				if slices.ContainsFunc(check.PossibleRequests, q.matchesRequest) {
					h.mark("possible_request")
				}
			}
			if reg.Handler != nil && q.file == reg.Handler.File && q.line > 0 {
				for _, check := range reg.PathChecks {
					if q.line == check.Line {
						h.mark("path_check")
					}
					if slices.Contains(check.Via, q.line) {
						h.mark("path_forward")
					}
				}
			}
			if span := reg.Handler; span != nil && q.file == span.File && (q.line == 0 || q.line >= span.Start && q.line <= span.End) {
				h.mark("handler")
			}
		}
		if q.line > 0 && len(h.Registrations) == 1 {
			for _, key := range h.goKeys {
				if !safeContextHit(ContextHit{Producer: h.Service, Call: key.Encode, Registration: key.Writer, Declaration: key.Location}) {
					continue
				}
				switch {
				case q.matches(key.Location):
					h.mark("response_key")
				case key.Declared && q.matches(cmp.Or(key.Writer, key.Encode)):
					h.mark("response_writer")
				default:
					continue
				}
				h.addResponseKey(key)
			}
		}
		clonedSpecs := false
		for i, spec := range h.Specs {
			if use, ok := uses[spec.Path][h.Operation]; ok && (spec.Path != q.file || !spec.contains(q.line)) {
				if !clonedSpecs {
					h.Specs = slices.Clone(h.Specs)
					clonedSpecs = true
				}
				h.Specs[i].ReferenceLines = use.Lines
				if spec.Path == q.file {
					h.mark("contract_component")
					h.Specs[i].Definition = &OperationRange{Start: use.Start, End: use.End}
				} else {
					h.mark("sibling_reference")
					h.Specs[i].SiblingLines = use.SiblingLines
				}
				continue
			}
			if spec.Path != q.file {
				continue
			}
			if spec.contains(q.line) {
				h.mark("contract")
			} else if tr, ok := spec.matchType(q.line); ok {
				h.mark("contract_type")
				if !clonedSpecs {
					h.Specs = slices.Clone(h.Specs)
					clonedSpecs = true
				}
				h.Specs[i].Definition = &OperationRange{Start: tr.Start, End: tr.End}
			}
		}
		for _, call := range h.Calls {
			if kind, field := call.queueMatch(q); kind != "" {
				h.mark(kind)
				if field != "" {
					h.PayloadField = h.queueField(field)
				}
			}
			if call.matchesSite(q) {
				h.mark("caller")
			}
			if slices.ContainsFunc(call.ClientCalls, q.matches) {
				h.mark("client_call")
			}
			if call.requestMatches(q) {
				h.mark("request_literal")
			}
			if call.readMatches(q) {
				h.mark("response_read")
				if q.line > 0 {
					h.matchReads(q, call)
				}
			}
		}
		if len(h.MatchedBy) == 0 {
			continue
		}
		if !h.safe() {
			filtered = true
			continue
		}
		if len(h.readFields) > 0 && len(h.Registrations) == 1 && !slices.Contains(h.MatchedBy, "response_key") {
			for _, key := range h.goKeys {
				if h.readFields[key.Field] && safeContextHit(ContextHit{Producer: h.Service, Call: key.Encode, Declaration: key.Location, Registration: key.Writer}) {
					h.addResponseKey(key)
				}
			}
		}
		if slices.ContainsFunc(h.Registrations, func(reg ImpactRegistration) bool { return len(reg.PathChecks) > 0 }) {
			r.Unknowns = appendUnique(r.Unknowns, pathCheckNote)
		}
		h.prepare(q)
		if h.Payload != nil {
			r.Unknowns = appendUnique(r.Unknowns, queuePayloadNote)
		}
		if slices.Contains(h.MatchedBy, "request_literal") {
			r.Unknowns = appendUnique(r.Unknowns, requestLiteralNote)
		}
		if slices.Contains(h.MatchedBy, "sibling_reference") {
			h.Watch = nil
			r.Unknowns = appendUnique(r.Unknowns, "A literal reference names the queried sibling file. Check sibling_lines in that file. A passing gate does not verify changes to shared components in separate files.")
		}
		if slices.Contains(h.MatchedBy, "contract_component") {
			r.Unknowns = appendUnique(r.Unknowns, "Reference lines trace one literal path from an operation to the component. Other paths and caller field use are unknown.")
		}
		if write, ok := h.writes[q.line]; ok && h.Contract == "matched" && slices.Contains(h.MatchedBy, "handler") {
			h.Write = &write
		}
		r.Results = append(r.Results, &h)
	}
	var matchedWireType, matchedWireConst, matchedCodec bool
	if len(r.Results) == 0 {
		if defs := index.wireDefs[q.file]; len(defs) > 0 {
			wireKinds := map[reviewOperation][]string{}
			traces := map[reviewOperation]*HTTPResultTrace{}
			decodes := map[reviewOperation]*wireuse.HandlerDecode{}
			for _, d := range defs {
				if q.line != 0 && (q.line < d.Start || q.line > d.End) {
					continue
				}
				for _, op := range d.Ops {
					if trace := d.decodes[op]; earlierDecode(trace, decodes[op]) {
						decodes[op] = trace
					}
					if trace := d.responses[op]; trace != nil && earlierResponse(trace, traces[op]) {
						traces[op] = trace
					}
					if !slices.Contains(wireKinds[op], d.Kind) {
						wireKinds[op] = append(wireKinds[op], d.Kind)
					}
				}
			}
			for op, kinds := range wireKinds {
				entry := index.hits[op]
				if entry == nil {
					continue
				}
				h := *entry
				h.HTTPResult = traces[op]
				h.HandlerDecode = decodes[op]
				for _, kind := range kinds {
					h.mark(kind)
					if kind == "wire_type" || kind == "wire_result" {
						matchedWireType = true
					} else if kind == "wire_codec" {
						matchedCodec = true
					} else if kind == "wire_const" {
						matchedWireConst = true
					}
				}
				if !h.safe() {
					filtered = true
					continue
				}
				h.prepare(q)
				r.Results = append(r.Results, &h)
			}
		}
	}
	if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return h.HandlerDecode != nil }) {
		r.Unknowns = appendUnique(r.Unknowns, "Check request input at handler_decode. A wrapper can change the data. Caller keys and deployed readers are unknown.")
	}
	if matchedWireType {
		r.Unknowns = appendUnique(r.Unknowns, wireTypeUnknownNote)
	}
	if matchedCodec {
		r.Unknowns = appendUnique(r.Unknowns, wireCodecUnknownNote)
	}
	if matchedWireConst {
		r.Unknowns = appendUnique(r.Unknowns, wireConstUnknownNote)
	}
	if filtered {
		r.Unknowns = append(r.Unknowns, "Some identifiers or paths were filtered.")
	}
	if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return h.Omitted > 0 }) {
		r.Unknowns = append(r.Unknowns, "Some locations are omitted. Search tessera_context by operation to page through call sites.")
	}
	if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return h.SDKRequests != nil }) {
		r.Unknowns = appendUnique(r.Unknowns, requestNote)
	}
	if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return h.SDK != nil }) {
		r.Unknowns = appendUnique(r.Unknowns, sdkNote)
	}
	if index.invalid {
		r.Unknowns = append(r.Unknowns, "Some contracts failed validation. Literal declarations in those files are unverified.")
	}
	r.finish(limit, offset)
	if r.Total == 0 && q.line > 0 && offset == 0 {
		if d := index.dynamic[fmt.Sprintf("%s:%d", q.file, q.line)]; d != nil {
			r.DynamicPath = d
			r.NextAction = fmt.Sprintf("Check the runtime value of path segment %d at %s. Trace each candidate registration before attributing the request.", d.Segment, d.Call)
			r.Unknowns = append(r.Unknowns, "Candidate routes share a path shape. The actual operation is unresolved and these candidates are excluded from caller evidence.")
		}
	}
	if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool {
		return slices.ContainsFunc(h.Calls, func(c AgentCall) bool { return c.Read.Location != "" })
	}) {
		r.Unknowns = append(r.Unknowns, "A possible JSON property read is a source hint. The response status, actual execution and handling of missing data are unknown.")
		if r.Status == "located" && len(r.Results) == 1 && slices.Contains(r.Results[0].MatchedBy, "response_read") {
			r.NextAction = "Test the caller with the property present, absent and null. Check the actual response status before relying on the result."
		}
	}
	if r.Status == "located" && len(r.Results) == 1 && slices.Contains(r.Results[0].MatchedBy, "client_call") {
		r.Unknowns = append(r.Unknowns, "The imported client call links this location to an HTTP request. Response handling and field usage are unknown.")
		r.NextAction = "Follow the imported method to the request and inspect how the caller handles the response."
	}
	if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return len(h.ResponseKeys) > 0 }) {
		if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool {
			return slices.ContainsFunc(h.ResponseKeys, func(k discovery.GoResponseKey) bool { return k.Declared })
		}) {
			r.Unknowns = append(r.Unknowns, "Declared Go fields describe a possible JSON object. Nil results, omitted values and custom encoding may change the actual response.")
		} else {
			r.Unknowns = append(r.Unknowns, "A literal Go response key does not establish which clients read it.")
		}
		if r.Status == "located" {
			r.NextAction = "Check the cited encoder and run the client with the key present, absent and null."
		}
	}
	if slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return h.Write != nil }) {
		r.Unknowns = append(r.Unknowns, "A dictionary assignment does not prove the key is returned or read. Response names cover explicit top-level properties in supported JSON successes.")
		if r.Status == "located" && slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return h.Write != nil && !h.Write.Named }) {
			r.NextAction = "Check whether the assigned key reaches the response. If so, test callers with the key present, absent and null. A spec watch alone cannot track an unnamed key."
		}
	}
}

func (h *ImpactHit) addResponseKey(key discovery.GoResponseKey) {
	if len(h.ResponseKeys) < 5 {
		h.ResponseKeys = append(h.ResponseKeys, key)
	} else {
		h.OmittedKeys++
	}
}

// Only a property access identifies a field. A client invocation or query
// binding may feed many different reads, even across files.
func (h *ImpactHit) matchReads(q impactQuery, call AgentCall) {
	match := func(read discovery.ResponseRead) {
		if q.matches(read.Location) {
			if h.readFields == nil {
				h.readFields = map[string]bool{}
			}
			h.readFields[read.Field] = true
		}
	}
	match(call.Read)
	for _, read := range call.AdditionalReads {
		match(read)
	}
}

func (h *ImpactHit) mark(kind string) {
	if !slices.Contains(h.MatchedBy, kind) {
		h.MatchedBy = append(h.MatchedBy, kind)
	}
}

func (h *ImpactHit) safe() bool {
	if trace := h.HandlerDecode; trace != nil && !safeContextHit(ContextHit{Producer: h.Service, Operation: trace.Type, Call: trace.Location, Declaration: trace.StrictAt, Registration: trace.BodyRead, CheckLocation: trace.Call}) {
		return false
	}
	if trace := h.HTTPResult; trace != nil && !safeContextHit(ContextHit{Producer: h.Service, Call: trace.Call, Declaration: trace.Result, Registration: trace.Encode}) {
		return false
	}
	row := ContextHit{Producer: h.Service, Operation: h.Operation}
	if !safeContextHit(row) {
		return false
	}
	for _, reg := range h.Registrations {
		for _, site := range reg.Constants {
			if !safeContextHit(ContextHit{Producer: h.Service, Declaration: site}) {
				return false
			}
		}
		for _, c := range reg.PathChecks {
			for _, hint := range c.PossibleRequests {
				if !safeContextHit(ContextHit{Producer: h.Service, RequestHint: hint.Request, InvocationHint: hint.Invocation}) {
					return false
				}
			}
		}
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

// Resolve the operation before projecting or limiting any evidence.
func (h *ImpactHit) identify() {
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
}

func (h *ImpactHit) prepare(q impactQuery) {
	h.Registrations = slices.Clone(h.Registrations)
	h.SDKRequests = h.SDKRequests.sample(q.sdkSite)
	h.Specs = slices.Clone(h.Specs)
	slices.Sort(h.MatchedBy)
	slices.SortFunc(h.Registrations, func(a, b ImpactRegistration) int { return strings.Compare(a.Location, b.Location) })
	slices.SortFunc(h.Specs, func(a, b ImpactSpec) int { return strings.Compare(a.Path, b.Path) })
	h.Calls = sampleCalls(slices.Clone(h.Calls), q)
	h.identify()
	const capSites = 5
	trim := func(n int) int {
		h.Omitted += max(n-capSites, 0)
		return min(n, capSites)
	}
	h.Calls = h.Calls[:trim(len(h.Calls))]
	for i := range h.Calls {
		h.Calls[i].Decoder = focusedDecoder(h.Calls[i].Decoder, h.PayloadField)
		h.Calls[i].focusReads(q, h.ResponseKeys)
	}
	h.Registrations = h.Registrations[:trim(len(h.Registrations))]
	for i := range h.Registrations {
		reg := &h.Registrations[i]
		if len(reg.PathChecks) == 0 || reg.Handler == nil {
			continue
		}
		reg.PathChecks = slices.Clone(reg.PathChecks)
		if q.line > 0 || q.file != reg.Handler.File {
			slices.SortStableFunc(reg.PathChecks, func(a, b discovery.PathCheck) int {
				rank := func(p discovery.PathCheck) int {
					if slices.ContainsFunc(p.PossibleRequests, q.matchesRequest) {
						return 0
					}
					if q.file != reg.Handler.File {
						return 2
					}
					if p.Line == q.line {
						return 0
					}
					if slices.Contains(p.Via, q.line) {
						return 1
					}
					return 2
				}
				return cmp.Compare(rank(a), rank(b))
			})
		}
		const limit = 12
		if len(reg.PathChecks) > limit {
			reg.OmittedChecks = len(reg.PathChecks) - limit
			reg.PathChecks = reg.PathChecks[:limit]
		}
		for j := range reg.PathChecks {
			check := &reg.PathChecks[j]
			if len(check.PossibleRequests) > 3 {
				hints := slices.Clone(check.PossibleRequests)
				if k := slices.IndexFunc(hints, q.matchesRequest); k >= 3 {
					hints[0], hints[k] = hints[k], hints[0]
				}
				check.OmittedRequests = len(hints) - 3
				check.PossibleRequests = hints[:3]
			}
		}
	}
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
	case slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return slices.Contains(h.MatchedBy, "sibling_reference") }):
		r.Status = "incomplete"
		r.NextAction = "Check reference_lines in each referring contract. Bundle each revision with its own dependencies and repeat the comparison."
	case slices.ContainsFunc(r.Results, func(h *ImpactHit) bool { return len(h.MatchedBy) == 1 && h.MatchedBy[0] == "possible_request" }):
		r.Status = "incomplete"
		r.NextAction = "Check the configured base URL. The request matches a path check but its destination is unknown."
	case rank(r.Results[0]) == 2:
		r.Status = "incomplete"
		r.NextAction = "Verify contract ownership and validation before attributing callers to a specific interface."
	}
	if offset == 0 && r.Total > limit {
		r.allMatches = r.Results
	}
	r.Results, r.NextOffset = reviewPage(r.Results, limit, offset)
	if len(r.Results) == 0 && r.Total > 0 {
		r.NextAction = "Retry with a smaller offset or omit offset."
	} else if r.Status == "incomplete" && len(r.Results) > 0 && r.Results[0].Contract == "invalid" && !slices.Contains(r.Results[0].MatchedBy, "sibling_reference") &&
		slices.ContainsFunc(r.Results[0].Specs, func(s ImpactSpec) bool { return s.Issue != nil }) {
		r.NextAction = checkDocumentIssue
	}
}

func (r *ImpactReport) enrichServerConsumers(byProducer map[string][]ServerConsumer, status *ServerLookupStatus, limit int) {
	r.ServerStatus = status
	if status.Status == "ok" && status.ProducersMatched > 0 && len(r.Unknowns) > 0 {
		r.Unknowns[0] = "Direct local static evidence enriched with read-only Tessera server dependencies. Unregistered services, uninstrumented traffic and undeclared field reads may still be missing."
	}
	for _, g := range status.Gaps {
		r.Unknowns = appendUnique(r.Unknowns, g)
	}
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
		if len(matched) > limit {
			hit.ServerOmitted = len(matched) - limit
			matched = matched[:limit]
		}
		hit.ServerConsumers = matched
	}
}
