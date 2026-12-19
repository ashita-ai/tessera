package localreview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/sourcefs"
)

const directoryScopeNote = "Current files only. Reviews and watches require a Git baseline. Restart after the first commit."

const workspaceScopeNote = "Current files across the selected inputs, including untracked source. Use the exact returned paths. Git comparisons require a single checkout."

type CheckoutContext struct {
	HTTPRoutes    *HTTPRouteCoverage       `json:"http_routes,omitempty"`
	Next          *mcp.RouteContextRequest `json:"next_arguments,omitempty"`
	Preflight     *TrafficPreflight        `json:"preflight_arguments,omitempty"`
	OmittedSites  int                      `json:"omitted_locations,omitempty"`
	responseCodes map[routeIdentity][]string
	Scope         string          `json:"scope"`
	Commit        string          `json:"commit,omitempty"`
	Coverage      ContextCoverage `json:"coverage"`
	TotalMatches  int             `json:"total_matches"`
	Omitted       int             `json:"omitted"`
	NextOffset    int             `json:"next_offset,omitempty"`
	Results       []ContextHit    `json:"results"`
	Unknowns      []string        `json:"unknowns"`
	NextAction    string          `json:"next_action"`
}

type ContextCoverage struct {
	SDKMethods          int `json:"generated_sdk_methods,omitempty"`
	MessageDeclarations int `json:"message_declarations,omitempty"`
	ServiceLinks        int `json:"service_links"`
	Services            int `json:"services"`
	Specs               int `json:"specs"`
	InvalidSpecs        int `json:"invalid_specs"`
	Registrations       int `json:"registrations"`
	MatchedOperations   int `json:"matched_operations"`
	CallerLinks         int `json:"caller_links"`
	FilteredEntries     int `json:"filtered_entries"`
}

const sdkNote = "Generated SDK methods describe possible requests only. Check imports and actual invocations before claiming usage."

const pathCheckNote = "Path checks are literal URI comparisons in source. A guard may reject the request. Only the parent operation is registered. Possible requests match a method and path with an unknown destination."

// Project only source coordinates and API identities. Discovery also holds
// raw manifests, parser diagnostics, environment hints and owner identities.
type ContextHit struct {
	RouteIssue     string                 `json:"route_issue,omitempty"`
	StaticCallers  *int                   `json:"static_callers,omitempty"`
	InterfaceID    string                 `json:"interface_id,omitempty"`
	InterfaceName  string                 `json:"interface_name,omitempty"`
	Issue          *DocumentIssue         `json:"document_issue,omitempty"`
	SDKRequests    *SDKRequests           `json:"possible_sdk_requests,omitempty"`
	SDK            *SDKSurface            `json:"generated_sdk,omitempty"`
	Message        discovery.MessageCodec `json:"message,omitzero"`
	RequestHint    string                 `json:"possible_request,omitempty"`
	InvocationHint string                 `json:"possible_invocation,omitempty"`
	PathChecks     int                    `json:"path_checks,omitempty"`
	CheckedPath    string                 `json:"checked_path,omitempty"`
	CheckLocation  string                 `json:"check_location,omitempty"`
	CheckFunction  string                 `json:"check_function,omitempty"`
	Collector      *CollectorHints        `json:"possible_otlp_exports,omitempty"`
	Declaration    string                 `json:"declaration,omitempty"`
	Source         string                 `json:"source"`
	Producer       string                 `json:"producer"`
	Operation      string                 `json:"operation,omitempty"`
	Route          string                 `json:"route,omitempty"`
	Consumer       string                 `json:"consumer,omitempty"`
	Call           string                 `json:"call,omitempty"`
	Registration   string                 `json:"registration,omitempty"`
	Handler        string                 `json:"handler,omitempty"`
	SpecPath       string                 `json:"spec_path,omitempty"`
	ServiceRoot    string                 `json:"service_root,omitempty"`
}

// OpenRoot confines accesses, including manifest references. Reject links
// inside that root too, even on an explicit path that bypasses WalkDir.
type contextTree struct {
	ctx      context.Context
	root     *os.Root
	snapshot fs.FS
	cursor   *sourcefs.Cursor
}

func (t *contextTree) Open(name string) (fs.File, error) {
	if t.snapshot != nil {
		if err := t.ctx.Err(); err != nil {
			return nil, err
		}
		return t.snapshot.Open(name)
	}
	if t.cursor == nil {
		t.cursor = sourcefs.NewCursor(t.ctx)
	}
	return t.cursor.Open(t.root, name)
}

func (t *contextTree) close() {
	if t.cursor != nil {
		t.cursor.Close()
	}
}

func (p *Project) Context(ctx context.Context, query string, limit, offset int) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 5
	}
	if offset < 0 {
		return nil, errors.New("offset must be nonnegative")
	}
	limit = min(limit, 20)
	idx, err := p.localContext(ctx)
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	result := idx.search(q)
	localProducers := idx.producers
	if p.server != nil && len(localProducers) > 0 {
		if len(localProducers) > maxServerContextProducers {
			result.Unknowns = appendUnique(result.Unknowns, fmt.Sprintf("Only the first %d local producers were checked on the server. Use tessera_plan for one exact operation.", maxServerContextProducers))
			localProducers = localProducers[:maxServerContextProducers]
		}
		byProducer, status := lookupServerConsumers(ctx, p.server, localProducers, serverSelection{query: q})
		if status.Status == "ok" && status.ProducersMatched > 0 && len(result.Unknowns) > 0 {
			result.Unknowns[0] = "Local static evidence enriched with read-only Tessera server dependencies. Dynamic routes, unregistered services and uninstrumented traffic may still be missing."
		}
		for _, g := range status.Gaps {
			result.Unknowns = appendUnique(result.Unknowns, g)
		}
		for _, prod := range localProducers {
			for _, sc := range byProducer[prod] {
				result.add(sc.contextHit())
			}
		}
	}
	result.finalize(q, limit, offset, p.SourceOnly())
	return result, nil
}

func (sc ServerConsumer) contextHit() ContextHit {
	hit := ContextHit{Source: sc.Provenance, Producer: sc.Producer, Consumer: sc.Consumer, Call: sc.CallSite, InterfaceID: sc.InterfaceID, InterfaceName: sc.InterfaceName}
	if op := cmp.Or(sc.ContractOperationKey, sc.OperationKey); op != "*" || sc.Provenance == ProvenanceServerDeclared {
		hit.Operation = op
	}
	return hit
}

// scanProject keeps checkout access identical for all local source queries.
// The callback can only inspect the process's fixed tree during the scan.
func (p *Project) scanProject(ctx context.Context, visit func(fs.FS, *discovery.AutoDetectResult)) error {
	return p.scanAt(ctx, p.head, visit)
}

func (p *Project) scanAt(ctx context.Context, commit string, visit func(fs.FS, *discovery.AutoDetectResult)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.workspace != nil {
		_, err := p.workspace.Scan(ctx, discovery.AutoDetectOptions{}, visit)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("cannot scan the selected workspace. Check the local inputs and service names with tessera scan")
		}
		return nil
	}
	scan := func(tree fs.FS) error {
		found, err := discovery.AutoDetectFS(p.dir, tree, discovery.AutoDetectOptions{})
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		visit(tree, found)
		return ctx.Err()
	}
	return p.localTree(ctx, commit, scan)
}

// Single-project source lookups share the confinement and snapshot rules
// even when they have no need for a full discovery pass.
func (p *Project) localTree(ctx context.Context, commit string, scan func(fs.FS) error) error {
	var err error
	if commit != "" {
		err = DiscoverySnapshot(ctx, p.dir, commit, func(tree fs.FS) error { return scan(&contextTree{ctx: ctx, snapshot: tree}) })
	} else {
		info, statErr := os.Lstat(p.dir)
		if statErr != nil || !info.IsDir() {
			return errors.New("local source directory is unavailable or linked")
		}
		root, openErr := os.OpenRoot(p.dir)
		if openErr != nil {
			return errors.New("cannot open local source directory")
		}
		defer root.Close()
		tree := &contextTree{ctx: ctx, root: root}
		defer tree.close()
		err = scan(tree)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New("cannot scan local source. Check the selected directory, file permissions and project manifests")
	}
	return nil
}

// Keep only the projected local entries for a fixed commit. A search owns its
// display slices. Live server data and working files must be read again.
type contextIndex struct {
	base      CheckoutContext
	producers []string
	paths     []pathEntry
}
type pathEntry struct {
	hit      ContextHit
	requests []discovery.RequestHint
}

func (p *Project) localContext(ctx context.Context) (*contextIndex, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.pinnedContext != nil && p.head != "" && p.pinnedContext.base.Commit == p.head {
		return p.pinnedContext, nil
	}
	if p.pinnedTarget(p.head) {
		idx, err := p.scanIndexes(ctx, nil)
		return idx.pinnedContext, err
	}
	var index *contextIndex
	err := p.scanProject(ctx, func(tree fs.FS, found *discovery.AutoDetectResult) {
		index = p.buildContext(tree, found)
	})
	return index, err
}

func (p *Project) buildContext(tree fs.FS, found *discovery.AutoDetectResult) *contextIndex {
	result := CheckoutContext{Scope: "working_tree", Commit: p.head, Results: []ContextHit{},
		Unknowns: []string{"Static evidence only. Dynamic routes, external callers and live traffic may be missing."}}
	if p.workspace != nil {
		result.Scope = "workspace"
		result.Unknowns = append(result.Unknowns, workspaceScopeNote)
	} else if p.SourceOnly() {
		result.Unknowns = append(result.Unknowns, directoryScopeNote)
	} else if p.head != "" {
		result.Scope = "commit"
	} else {
		result.Unknowns = append(result.Unknowns, "Includes untracked source. Review compares tracked files only.")
	}

	index := &contextIndex{base: result}
	index.producers = index.collect(tree, found)
	index.base.HTTPRoutes = countHTTPRoutes(index.base.Results)
	return index
}

func (index *contextIndex) search(query string) CheckoutContext {
	r := index.base
	r.Unknowns = slices.Clone(r.Unknowns)
	r.Results = []ContextHit{}
	for _, hit := range index.base.Results {
		if query == "" || hit.matches(query) {
			if query == "" {
				hit.SDK = nil
				hit.SDKRequests = nil
			}
			r.Results = append(r.Results, hit)
		}
	}
	if query == "" {
		return r
	}
	for _, entry := range index.paths {
		branch := entry.hit
		method, _, _ := strings.Cut(branch.Operation, " ")
		for _, req := range entry.requests {
			if branch.RequestHint == "" || strings.Contains(strings.ToLower(req.Invocation), query) || strings.Contains(strings.ToLower(req.Request), query) {
				branch.RequestHint, branch.InvocationHint = req.Request, req.Invocation
			}
		}
		for _, field := range []string{method + " " + branch.CheckedPath, branch.CheckLocation, branch.CheckFunction, branch.RequestHint, branch.InvocationHint} {
			if strings.Contains(strings.ToLower(field), query) {
				r.add(branch)
				break
			}
		}
	}
	return r
}

func (index *contextIndex) collect(tree fs.FS, found *discovery.AutoDetectResult) []string {
	r := &index.base
	exports := collectorHints(found)
	idx := indexReviewCallers(found)
	r.Coverage = ContextCoverage{Specs: len(found.Specs), InvalidSpecs: len(idx.unreadable), MatchedOperations: len(found.RouteMatches)}
	r.Coverage.MessageDeclarations = len(found.MessageSites)
	for _, site := range found.MessageSites {
		r.add(ContextHit{Source: "message_codec", Producer: site.Service, Declaration: site.Location, Message: site.Message})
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
	r.Coverage.Registrations = len(locations)
	handlers := discovery.GoRouteHandlers(tree, locations)
	for loc, span := range discovery.JavaRouteSpans(tree, locations) {
		handlers[loc] = span.Name
	}
	for loc, span := range found.InheritedHandlers {
		handlers[loc] = span.Name
	}
	rust, checks := discovery.RustRouteEvidence(tree, found.RouteLocations)
	issueFor := routeIssues(found)
	ops := map[reviewOperation][]ContextHit{}
	for service, routes := range found.RouteLocations {
		for route, loc := range routes {
			m := matches[reviewOperation{service, route}]
			row := ContextHit{Source: "registration", Producer: service, Operation: route, Registration: loc, Handler: handlers[loc]}
			row.SDKRequests = appendRequests(nil, service, found.SDKRequests[service][route])
			if m.Operation != "" && m.Location == loc {
				if codes := found.ResponseCodes(m); len(codes) > 0 {
					if r.responseCodes == nil {
						r.responseCodes = map[routeIdentity][]string{}
					}
					r.responseCodes[routeIdentity{service, route, loc}] = codes
				}
				row.Operation, row.SpecPath = m.Operation, m.SpecPath
				if route != m.Operation {
					row.Route = route
				}
			} else {
				row.RouteIssue = issueFor(service, route)
			}
			row.Collector = exports[reviewOperation{service, route}]
			if span, ok := rust[loc]; ok {
				row.Handler = span.Name
				row.PathChecks = len(checks[loc])
				for _, check := range checks[loc] {
					branch := row
					branch.Source = "path_check"
					branch.CheckedPath = check.Path
					branch.CheckLocation = fmt.Sprintf("%s:%d", span.File, check.Line)
					branch.CheckFunction = check.Function
					index.paths = append(index.paths, pathEntry{branch, check.PossibleRequests})
				}
			}
			k := reviewOperation{service, row.Operation}
			ops[k] = append(ops[k], row)
		}
	}
	for file, keys := range idx.operations {
		for _, k := range keys {
			if !slices.ContainsFunc(ops[k], func(hit ContextHit) bool { return hit.SpecPath == file }) {
				ops[k] = append(ops[k], ContextHit{Source: "contract", Producer: k.service, Operation: k.key, SpecPath: file})
			}
		}
	}
	// Attach SDK coordinates only to an unambiguous, verified operation
	// from the same service. Do not manufacture a call or an extra row.
	for k, rows := range ops {
		if len(rows) == 1 && rows[0].SpecPath != "" {
			rows[0].SDK = matchingSDK(found, k)
			if sdk := rows[0].SDK; sdk != nil {
				r.Coverage.SDKMethods += len(sdk.Methods)
			}
		}
	}
	// A caller can name the operation without proving which of several
	// registrations or specifications handles the request.
	for k, deps := range idx.byOperation {
		base := ContextHit{Producer: k.service, Operation: k.key}
		if len(ops[k]) == 1 {
			base = ops[k][0]
			delete(ops, k)
		}
		for _, d := range deps {
			hit := base
			hit.Source, hit.Consumer, hit.Call = d.Source, d.Consumer, d.Evidence
			r.Coverage.CallerLinks++
			r.add(hit)
		}
	}
	// Service-level dependencies explain architecture without claiming
	// that a particular operation was called. Never echo environment values.
	for _, d := range found.Dependencies {
		if (d.Source == "code:http" || d.Source == "code:grpc" || d.Source == "code:queue" || d.Source == "code:workflow") && d.OperationKey != "" && d.OperationKey != "*" {
			continue
		}
		hit := ContextHit{Source: d.Source, Consumer: d.Consumer, Producer: d.Producer}
		if d.Source == "tessera.yaml" {
			hit.Declaration = d.Evidence
			if d.OperationKey != "*" {
				hit.Operation = d.OperationKey
			}
		}
		r.Coverage.ServiceLinks++
		r.add(hit)
	}
	if r.Coverage.ServiceLinks > 0 {
		r.Unknowns = append(r.Unknowns, "Service links without a call site are declarations or inferences. They do not prove an operation was called.")
	}
	for _, rows := range ops {
		for _, hit := range rows {
			r.add(hit)
		}
	}
	for _, spec := range found.Specs {
		if len(idx.operations[spec.RelPath]) == 0 {
			source := "contract"
			var issue *DocumentIssue
			if idx.unreadable[spec.RelPath] != nil {
				source = "unreadable_spec"
				// Preserve literal coordinates even when full validation failed.
				// Never add provisional declarations to caller attribution or watches.
				if spec.Protocol == domain.ProtocolOpenAPI {
					issue = openAPIIssue(spec.Content, idx.unreadable[spec.RelPath])
					for operation, sites := range openapi.OperationSites(spec.Content) {
						for _, site := range sites {
							if site.MethodLine > 0 {
								r.add(ContextHit{Source: "unverified_declaration", Producer: spec.ServiceName, Operation: operation, SpecPath: spec.RelPath, Issue: issue, Declaration: fmt.Sprintf("%s:%d", spec.RelPath, site.MethodLine)})
							}
						}
					}
				}
			}
			r.add(ContextHit{Source: source, Producer: spec.ServiceName, SpecPath: spec.RelPath, Issue: issue})
		}
	}
	producerSet := map[string]bool{}
	var producers []string
	addProducer := func(name string) {
		if name != "" && !producerSet[name] {
			producerSet[name] = true
			producers = append(producers, name)
		}
	}
	for _, s := range found.Services {
		if s.Kind == domain.NodeService {
			r.Coverage.Services++
			r.add(ContextHit{Source: "service", Producer: s.Name, ServiceRoot: s.RootPath})
			addProducer(s.Name)
		}
	}
	for _, spec := range found.Specs {
		addProducer(spec.ServiceName)
	}
	for service := range found.RouteLocations {
		addProducer(service)
	}
	slices.Sort(producers)
	return producers
}

func (r *CheckoutContext) finalize(query string, limit, offset int, sourceOnly bool) {
	slices.SortFunc(r.Results, func(a, b ContextHit) int {
		return cmp.Or(cmp.Compare(b.rank(query), a.rank(query)), cmp.Compare(a.Producer, b.Producer), cmp.Compare(a.Operation, b.Operation), cmp.Compare(a.InterfaceID, b.InterfaceID), cmp.Compare(a.InterfaceName, b.InterfaceName),
			cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.Call, b.Call), cmp.Compare(a.Registration, b.Registration), cmp.Compare(a.SpecPath, b.SpecPath), cmp.Compare(a.Route, b.Route), cmp.Compare(a.Source, b.Source), cmp.Compare(a.Message.Opcode, b.Message.Opcode), cmp.Compare(a.Message.Name, b.Message.Name), cmp.Compare(a.Declaration, b.Declaration), cmp.Compare(a.ServiceRoot, b.ServiceRoot), cmp.Compare(a.Handler, b.Handler), cmp.Compare(a.CheckedPath, b.CheckedPath), cmp.Compare(a.CheckLocation, b.CheckLocation), cmp.Compare(a.CheckFunction, b.CheckFunction), cmp.Compare(a.PathChecks, b.PathChecks), cmp.Compare(a.RequestHint, b.RequestHint), cmp.Compare(a.InvocationHint, b.InvocationHint))
	})
	r.Results = slices.Compact(r.Results)
	r.TotalMatches = len(r.Results)
	r.Results, r.NextOffset = reviewPage(r.Results, limit, offset)
	for i, h := range r.Results {
		r.Results[i].Collector = h.Collector.sample(func(site discovery.CollectorExport) bool { return strings.Contains(strings.ToLower(site.File), query) })
	}
	r.Omitted = r.TotalMatches - len(r.Results)
	r.NextAction = "Inspect the cited source before editing. Use tessera_impact for an exact file and line."
	if !sourceOnly {
		r.NextAction += " Use tessera_watch for an operation."
	}
	if slices.ContainsFunc(r.Results, func(h ContextHit) bool { return h.PathChecks > 0 }) {
		r.Unknowns = append(r.Unknowns, pathCheckNote)
	}
	if slices.ContainsFunc(r.Results, func(h ContextHit) bool { return h.Source == "message_codec" }) {
		r.Unknowns = append(r.Unknowns, "Message codecs are Java enum declarations only. Support, versions and actual messages are unverified. No compatibility watch is available for a codec.")
		if !slices.ContainsFunc(r.Results, func(h ContextHit) bool { return h.Source != "message_codec" }) {
			r.NextAction = "Inspect the enum and codec source. Check both encode and decode at the deployed protocol version."
		}
	}
	for i, h := range r.Results {
		if h.SDKRequests != nil {
			r.Results[i].SDKRequests = h.SDKRequests.sample(func(m discovery.SDKRequest) bool { return matchesSDKRequest(m, query) })
			r.Unknowns = appendUnique(r.Unknowns, requestNote)
		}
	}
	if slices.ContainsFunc(r.Results, func(h ContextHit) bool { return h.SDK != nil }) {
		r.Unknowns = append(r.Unknowns, sdkNote)
	} else if query == "" && r.Coverage.SDKMethods > 0 {
		r.Unknowns = append(r.Unknowns, "Search by operation or generated SDK method for serializer locations. Generated methods do not establish usage.")
	}
	if r.Coverage.InvalidSpecs > 0 {
		r.Unknowns = append(r.Unknowns, "Some API files failed validation. Unverified declarations are literal method locations only. Inspect the document before relying on them.")
	}
	if r.Coverage.FilteredEntries > 0 {
		r.Unknowns = append(r.Unknowns, "Some entries were filtered before search because their identifiers or paths were too long or unsafe to display.")
	}
	switch {
	case r.TotalMatches == 0 && query != "":
		r.NextAction = "Try a shorter service, operation, handler or source path, or omit query for an overview."
	case r.TotalMatches == 0:
		r.NextAction = "Select a directory with application source or API definitions using --local."
	case len(r.Results) == 0:
		r.NextAction = "Retry with a smaller offset or omit offset to start at the first match."
	case r.Results[0].Issue != nil:
		r.NextAction = checkDocumentIssue
	case r.Results[0].Source == "unverified_declaration" || r.Results[0].Source == "unreadable_spec":
		r.NextAction = "Inspect the contract and resolve its validation error before checking compatibility."
	case r.NextOffset > 0:
		r.NextAction = "Continue with next_offset or narrow the query by operation, service, handler or relative file path."
	}
}

func (h ContextHit) rank(query string) int {
	score := 0
	if h.SDK != nil && query != "" && slices.ContainsFunc(h.SDK.Methods, func(m discovery.SDKMethod) bool { return strings.EqualFold(m.Name, query) }) {
		score = 32
	}
	if h.Source == "message_codec" && query != "" {
		if strings.EqualFold(h.Message.Name, query) || strings.EqualFold(h.Message.Codec, query) || query == fmt.Sprintf("opcode %d", h.Message.Opcode) {
			return 32
		}
	}
	if query != "" {
		method, path, _ := strings.Cut(h.Operation, " ")
		if h.CheckedPath != "" && (strings.EqualFold(h.CheckedPath, query) || strings.EqualFold(method+" "+h.CheckedPath, query)) {
			return 64
		}
		switch {
		case strings.EqualFold(h.Operation, query), strings.EqualFold(h.Route, query), strings.EqualFold(path, query), strings.EqualFold(h.Handler, query):
			score = 32
		case strings.Contains(strings.ToLower(h.Operation), query+"/"):
			score = 16
		}
	}
	if h.Source == "unverified_declaration" {
		return score - 1
	}
	if h.SpecPath != "" {
		score++
	}
	if h.Registration != "" {
		score += 2
	}
	if h.Consumer != "" {
		score += 4
	}
	if h.Call != "" {
		score += 2
	}
	return score
}

var contextName = regexp.MustCompile(`^[[:alnum:]_.-]+$`)

func safeContextHit(hit ContextHit) bool {
	if !contextName.MatchString(hit.Producer) || hit.Consumer != "" && !contextName.MatchString(hit.Consumer) {
		return false
	}
	for _, name := range []string{hit.Message.Definition, hit.RequestHint, hit.InvocationHint, hit.CheckLocation, hit.Call, hit.Registration, hit.SpecPath, hit.ServiceRoot, hit.Declaration} {
		if name != "" && (!fs.ValidPath(name) || strings.Contains(name, "\\")) {
			return false
		}
	}
	for _, v := range []string{hit.InterfaceID, hit.InterfaceName, hit.Message.Definition, hit.Message.Codec, hit.Message.Name, hit.Message.Direction, hit.RequestHint, hit.InvocationHint, hit.CheckedPath, hit.CheckFunction, hit.CheckLocation, hit.Producer, hit.Consumer, hit.Operation, hit.Route, hit.Call, hit.Registration, hit.Handler, hit.SpecPath, hit.ServiceRoot, hit.Declaration} {
		// /@me is a common route segment. Reject URL authorities,
		// credentials, query strings and addresses elsewhere.
		if len(v) > 256 || strings.ContainsAny(v, "?#=") || strings.Contains(v, "://") ||
			strings.Contains(strings.ReplaceAll(v, "/@", "/"), "@") || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}

func (r *CheckoutContext) add(hit ContextHit) {
	if !safeContextHit(hit) {
		r.Coverage.FilteredEntries++
		return
	}
	r.Results = append(r.Results, hit)
}
func (hit ContextHit) matches(query string) bool {
	if hit.SDKRequests != nil && slices.ContainsFunc(hit.SDKRequests.Sites, func(m discovery.SDKRequest) bool { return matchesSDKRequest(m, query) }) {
		return true
	}
	if hit.SDK != nil {
		for _, m := range hit.SDK.Methods {
			if strings.Contains(strings.ToLower(m.Name), query) || strings.Contains(strings.ToLower(m.Definition), query) || strings.Contains(strings.ToLower(m.Serializer), query) {
				return true
			}
		}
	}
	if hit.Collector != nil && slices.ContainsFunc(hit.Collector.Sites, func(site discovery.CollectorExport) bool { return strings.Contains(strings.ToLower(site.File), query) }) {
		return true
	}
	if hit.Source == "message_codec" && strings.HasPrefix(query, "opcode ") {
		return query == fmt.Sprintf("opcode %d", hit.Message.Opcode)
	}
	if query == "" {
		return true
	}
	for _, v := range []string{hit.InterfaceID, hit.InterfaceName, hit.Message.Definition, hit.Message.Codec, hit.Message.Name, hit.Message.Direction, hit.RequestHint, hit.InvocationHint, hit.CheckedPath, hit.CheckFunction, hit.CheckLocation, hit.Producer, hit.Consumer, hit.Operation, hit.Route, hit.Call, hit.Registration, hit.Handler, hit.SpecPath, hit.ServiceRoot, hit.Declaration} {
		if strings.Contains(strings.ToLower(v), query) {
			return true
		}
	}
	return false
}

type SDKSurface struct {
	Methods []discovery.SDKMethod `json:"methods"`
	Omitted int                   `json:"omitted,omitempty"`
}

// Filter locations independently. An unsafe path should not suppress the
// underlying contract or an unrelated caller.
func matchingSDK(found *discovery.AutoDetectResult, k reviewOperation) *SDKSurface {
	items := found.SDKMethods[k.service][k.key]
	if len(items) == 0 {
		return nil
	}
	var result SDKSurface
	for _, m := range items {
		if len(result.Methods) >= 4 || !safeContextHit(ContextHit{Producer: k.service, Handler: m.Name, Declaration: m.Definition, Call: m.Serializer}) {
			result.Omitted++
			continue
		}
		result.Methods = append(result.Methods, m)
	}
	if len(result.Methods) == 0 {
		return nil
	}
	return &result
}
