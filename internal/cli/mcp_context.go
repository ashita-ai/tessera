package cli

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

const directoryScopeNote = "Current files only. Reviews and watches require a Git baseline. Restart after the first commit."

const workspaceScopeNote = "Current files across the selected inputs, including untracked source. Use the exact returned paths. Git comparisons require a single checkout."

type checkoutContext struct {
	Scope        string          `json:"scope"`
	Commit       string          `json:"commit,omitempty"`
	Coverage     contextCoverage `json:"coverage"`
	TotalMatches int             `json:"total_matches"`
	Omitted      int             `json:"omitted"`
	NextOffset   int             `json:"next_offset,omitempty"`
	Results      []contextHit    `json:"results"`
	Unknowns     []string        `json:"unknowns"`
	NextAction   string          `json:"next_action"`
}

type contextCoverage struct {
	ServiceLinks      int `json:"service_links"`
	Services          int `json:"services"`
	Specs             int `json:"specs"`
	InvalidSpecs      int `json:"invalid_specs"`
	Registrations     int `json:"registrations"`
	MatchedOperations int `json:"matched_operations"`
	CallerLinks       int `json:"caller_links"`
	FilteredEntries   int `json:"filtered_entries"`
}

// Project only source coordinates and API identities. Discovery also holds
// raw manifests, parser diagnostics, environment hints and owner identities.
type contextHit struct {
	Declaration  string `json:"declaration,omitempty"`
	Source       string `json:"source"`
	Producer     string `json:"producer"`
	Operation    string `json:"operation,omitempty"`
	Route        string `json:"route,omitempty"`
	Consumer     string `json:"consumer,omitempty"`
	Call         string `json:"call,omitempty"`
	Registration string `json:"registration,omitempty"`
	Handler      string `json:"handler,omitempty"`
	SpecPath     string `json:"spec_path,omitempty"`
	ServiceRoot  string `json:"service_root,omitempty"`
}

// OpenRoot confines accesses, including manifest references. Reject links
// inside that root too, even on an explicit path that bypasses WalkDir.
type contextTree struct {
	ctx      context.Context
	root     *os.Root
	snapshot fs.FS
	dir      string
	parent   *os.Root
}

func (t *contextTree) Open(name string) (fs.File, error) {
	if err := t.ctx.Err(); err != nil {
		return nil, err
	}
	if t.snapshot != nil {
		return t.snapshot.Open(name)
	}
	local, err := filepath.Localize(name)
	if err != nil || name == ".git" || strings.HasPrefix(name, ".git/") {
		return nil, fs.ErrInvalid
	}
	parent, err := t.directory(filepath.Dir(local))
	if err != nil {
		return nil, err
	}
	leaf := filepath.Base(local)
	info, err := parent.Lstat(leaf)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, fs.ErrNotExist
	}
	file, err := parent.Open(leaf)
	if err != nil {
		return nil, err
	}
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		file.Close()
		return nil, fs.ErrNotExist
	}
	return file, nil
}

func (t *contextTree) close() {
	if t.parent != nil {
		t.parent.Close()
		t.parent = nil
	}
}

// Reuse a single verified directory handle for runs of sibling files.
func (t *contextTree) directory(dir string) (*os.Root, error) {
	if dir == "." {
		return t.root, nil
	}
	if t.parent != nil && dir == t.dir {
		return t.parent, nil
	}
	var prefix string
	for part := range strings.SplitSeq(dir, string(filepath.Separator)) {
		prefix = filepath.Join(prefix, part)
		if info, err := t.root.Lstat(prefix); err != nil || !info.IsDir() {
			return nil, fs.ErrNotExist
		}
	}
	next, err := t.root.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	t.close()
	t.dir, t.parent = dir, next
	return next, nil
}

func (p *localProject) Context(ctx context.Context, query string, limit, offset int) (any, error) {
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
	result := checkoutContext{Scope: "working_tree", Commit: p.head, Results: []contextHit{},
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
	err := p.scanProject(ctx, func(tree fs.FS, found *discovery.AutoDetectResult) {
		result.search(tree, found, strings.ToLower(strings.TrimSpace(query)), limit, offset, p.SourceOnly())
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// scanProject keeps checkout access identical for all local source queries.
// The callback can only inspect the process's fixed tree during the scan.
func (p *localProject) scanProject(ctx context.Context, visit func(fs.FS, *discovery.AutoDetectResult)) error {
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
	var err error
	if p.head != "" {
		err = withReviewSnapshot(ctx, p.dir, p.head, func(tree fs.FS) error { return scan(&contextTree{ctx: ctx, snapshot: tree}) })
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

func (r *checkoutContext) search(tree fs.FS, found *discovery.AutoDetectResult, query string, limit, offset int, sourceOnly bool) {
	idx := indexReviewCallers(found)
	r.Coverage = contextCoverage{Specs: len(found.Specs), InvalidSpecs: len(idx.unreadable), MatchedOperations: len(found.RouteMatches)}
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
	ops := map[reviewOperation][]contextHit{}
	for service, routes := range found.RouteLocations {
		for route, loc := range routes {
			m := matches[reviewOperation{service, route}]
			row := contextHit{Source: "registration", Producer: service, Operation: route, Registration: loc, Handler: handlers[loc]}
			if m.Operation != "" && m.Location == loc {
				row.Operation, row.SpecPath = m.Operation, m.SpecPath
				if route != m.Operation {
					row.Route = route
				}
			}
			k := reviewOperation{service, row.Operation}
			ops[k] = append(ops[k], row)
		}
	}
	for file, keys := range idx.operations {
		for _, k := range keys {
			if !slices.ContainsFunc(ops[k], func(hit contextHit) bool { return hit.SpecPath == file }) {
				ops[k] = append(ops[k], contextHit{Source: "contract", Producer: k.service, Operation: k.key, SpecPath: file})
			}
		}
	}
	// A caller can name the operation without proving which of several
	// registrations or specifications handles the request.
	for k, deps := range idx.byOperation {
		base := contextHit{Producer: k.service, Operation: k.key}
		if len(ops[k]) == 1 {
			base = ops[k][0]
			delete(ops, k)
		}
		for _, d := range deps {
			hit := base
			hit.Source, hit.Consumer, hit.Call = d.Source, d.Consumer, d.Evidence
			r.Coverage.CallerLinks++
			r.add(hit, query)
		}
	}
	// Service-level dependencies explain architecture without claiming
	// that a particular operation was called. Never echo environment values.
	for _, d := range found.Dependencies {
		if (d.Source == "code:http" || d.Source == "code:grpc") && d.OperationKey != "" && d.OperationKey != "*" {
			continue
		}
		hit := contextHit{Source: d.Source, Consumer: d.Consumer, Producer: d.Producer}
		if d.Source == "tessera.yaml" {
			hit.Declaration = d.Evidence
			if d.OperationKey != "*" {
				hit.Operation = d.OperationKey
			}
		}
		r.Coverage.ServiceLinks++
		r.add(hit, query)
	}
	if r.Coverage.ServiceLinks > 0 {
		r.Unknowns = append(r.Unknowns, "Service links without a call site are declarations or inferences. They do not prove an operation was called.")
	}
	for _, rows := range ops {
		for _, hit := range rows {
			r.add(hit, query)
		}
	}
	for _, spec := range found.Specs {
		if len(idx.operations[spec.RelPath]) == 0 {
			source := "contract"
			if idx.unreadable[spec.RelPath] != nil {
				source = "unreadable_spec"
			}
			r.add(contextHit{Source: source, Producer: spec.ServiceName, SpecPath: spec.RelPath}, query)
		}
	}
	for _, s := range found.Services {
		if s.Kind == domain.NodeService {
			r.Coverage.Services++
			r.add(contextHit{Source: "service", Producer: s.Name, ServiceRoot: s.RootPath}, query)
		}
	}
	slices.SortFunc(r.Results, func(a, b contextHit) int {
		return cmp.Or(cmp.Compare(b.rank(query), a.rank(query)), cmp.Compare(a.Producer, b.Producer), cmp.Compare(a.Operation, b.Operation),
			cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.Call, b.Call), cmp.Compare(a.Registration, b.Registration), cmp.Compare(a.SpecPath, b.SpecPath), cmp.Compare(a.Route, b.Route), cmp.Compare(a.Source, b.Source), cmp.Compare(a.Declaration, b.Declaration), cmp.Compare(a.ServiceRoot, b.ServiceRoot), cmp.Compare(a.Handler, b.Handler))
	})
	r.Results = slices.Compact(r.Results)
	r.TotalMatches = len(r.Results)
	r.Results, r.NextOffset = reviewPage(r.Results, limit, offset)
	r.Omitted = r.TotalMatches - len(r.Results)
	r.NextAction = "Inspect the cited source before editing. Use tessera_impact for an exact file and line."
	if !sourceOnly {
		r.NextAction += " Use tessera_watch for an operation."
	}
	if r.Coverage.InvalidSpecs > 0 {
		r.Unknowns = append(r.Unknowns, "Some API files could not be parsed. Their operations may be missing.")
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
	case r.NextOffset > 0:
		r.NextAction = "Continue with next_offset or narrow the query by operation, service, handler or relative file path."
	}
}

func (h contextHit) rank(query string) int {
	score := 0
	if query != "" {
		_, path, _ := strings.Cut(h.Operation, " ")
		switch {
		case strings.EqualFold(h.Operation, query), strings.EqualFold(h.Route, query), strings.EqualFold(path, query), strings.EqualFold(h.Handler, query):
			score = 32
		case strings.Contains(strings.ToLower(h.Operation), query+"/"):
			score = 16
		}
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

func safeContextHit(hit contextHit) bool {
	if !contextName.MatchString(hit.Producer) || hit.Consumer != "" && !contextName.MatchString(hit.Consumer) {
		return false
	}
	for _, name := range []string{hit.Call, hit.Registration, hit.SpecPath, hit.ServiceRoot, hit.Declaration} {
		if name != "" && (!fs.ValidPath(name) || strings.Contains(name, "\\")) {
			return false
		}
	}
	for _, v := range []string{hit.Producer, hit.Consumer, hit.Operation, hit.Route, hit.Call, hit.Registration, hit.Handler, hit.SpecPath, hit.ServiceRoot, hit.Declaration} {
		// /@me is a common route segment. Reject URL authorities,
		// credentials, query strings and addresses elsewhere.
		if len(v) > 256 || strings.ContainsAny(v, "?#=") || strings.Contains(v, "://") ||
			strings.Contains(strings.ReplaceAll(v, "/@", "/"), "@") || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}

func (r *checkoutContext) add(hit contextHit, query string) {
	if !safeContextHit(hit) {
		r.Coverage.FilteredEntries++
		return
	}
	match := query == ""
	for _, v := range []string{hit.Producer, hit.Consumer, hit.Operation, hit.Route, hit.Call, hit.Registration, hit.Handler, hit.SpecPath, hit.ServiceRoot, hit.Declaration} {
		if !match && strings.Contains(strings.ToLower(v), query) {
			match = true
		}
	}
	if match {
		r.Results = append(r.Results, hit)
	}
}
