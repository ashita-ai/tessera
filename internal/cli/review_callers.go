package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// Caller evidence is advisory. It can never downgrade a breaking verdict.
type reviewCallerScan struct {
	Commit  string `json:"commit"`
	Summary string `json:"summary"`
	Error   string `json:"error,omitempty"`
}

// Each explore session owns one index for its fixed project directory.
// Only the base commit is reusable. Parse the working tree on every request.
type reviewCallerIndex struct {
	reads         map[string]discovery.ResponseRead
	registrations map[string]map[string]string
	matches       []domain.RouteMatch
	declarations  map[reviewOperation][]domain.InferredDepInfo
	wire          *wireCallIndex
	routes        *discovery.RouteIndex
	commit        string
	owners        map[reviewOperation]int
	operations    map[string][]reviewOperation
	unreadable    map[string]error
	byOperation   map[reviewOperation][]domain.InferredDepInfo
}

func (idx *reviewCallerIndex) annotate(ctx context.Context, dir string, r *reviewReport, routes bool) {
	routes = routes || r.freeze
	if routes {
		r.RouteScan = newReviewRouteScan(r.BaseCommit)
		if r.freeze && r.HeadCommit == "" {
			if err := checkFreezeIndex(ctx, dir); err != nil {
				r.RouteScan.Error = err.Error()
				return
			}
		}
	}
	wire := r.WireScan.hasDecoders()
	if r.Breaking > 0 || wire {
		r.CallerScan = &reviewCallerScan{
			Commit:  r.BaseCommit,
			Summary: "Possible callers from tracked source in the base revision. Missing matches do not establish that an operation is unused.",
		}
	} else if !routes || (len(r.edits) == 0 && r.candidate == nil) {
		return
	}
	if idx.commit != r.BaseCommit || wire && idx.wire == nil {
		var next reviewCallerIndex
		err := withReviewSnapshot(ctx, dir, r.BaseCommit, func(tree fs.FS) error {
			project, err := filepath.Abs(dir)
			if err != nil {
				return err
			}
			found, err := discovery.AutoDetectFS(project, tree, discovery.AutoDetectOptions{})
			if err != nil {
				return err
			}
			next = indexReviewCallers(found)
			if wire {
				next.wire = indexWireCalls(tree, found)
			}
			return ctx.Err()
		})
		if err != nil {
			if r.CallerScan != nil {
				r.CallerScan.Error = err.Error()
			}
			if routes {
				r.RouteScan.Error = err.Error()
			}
			return
		}
		next.commit = r.BaseCommit
		*idx = next
	}
	if wire {
		idx.wire.match(r.WireScan, r.candidate != nil)
	}
	if r.Breaking > 0 {
		r.matchCallers(idx)
	}
	if routes {
		if len(r.edits) == 0 && r.candidate != nil {
			*r.candidate = *idx
			return
		}
		if err := r.RouteScan.compare(ctx, dir, r.HeadCommit, idx.routes, r.candidate, r.edits); err != nil {
			r.RouteScan.Error = err.Error()
		} else if r.freeze {
			r.compareRouteCallers(ctx, dir, idx.routes)
		}
	}
	if r.Breaking != 0 || r.RouteScan != nil && len(r.RouteScan.Removed) > 0 {
		idx.watchArgumentsForReview(r)
	}
}

type reviewOperation struct {
	service, key string
}

// A physical file may be split into several service-specific contracts.
// Resolve keys from each projection before grouping them by source path.
func reviewOperations(reg *engine.Registry, spec discovery.AutoDetectSpec, includeFields bool) ([]reviewOperation, map[string]openapi.ResponseKeySet, error) {
	// ResponseKeys uses the same parser and operation keys. Avoid a second
	// parse of large documents when a caller or handler needs field evidence.
	if includeFields && spec.Protocol == domain.ProtocolOpenAPI {
		shapes, err := openapi.ResponseKeys(spec.Content)
		keys := make([]reviewOperation, 0, len(shapes))
		for key := range shapes {
			keys = append(keys, reviewOperation{spec.ServiceName, key})
		}
		slices.SortFunc(keys, func(a, b reviewOperation) int { return cmp.Compare(a.key, b.key) })
		return keys, shapes, err
	}
	eng, err := reg.Get(spec.Protocol)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := eng.Parse(spec.Content)
	if err != nil {
		return nil, nil, err
	}
	keys := make([]reviewOperation, 0, len(parsed.Operations))
	for _, op := range parsed.Operations {
		keys = append(keys, reviewOperation{spec.ServiceName, op.Key})
	}
	return keys, nil, nil
}

func indexReviewCallers(found *discovery.AutoDetectResult) reviewCallerIndex {
	reg := newEngineRegistry()
	// A dependency names a service and operation. If two documents on the
	// same service expose that key, it cannot identify either interface.
	owners := map[reviewOperation]int{}
	operations := map[string][]reviewOperation{}
	unreadable := map[string]error{}
	shapes := map[reviewOperation]openapi.ResponseKeySet{}
	for _, spec := range found.Specs {
		keys, responses, err := reviewOperations(reg, spec, len(found.ResponseReads) > 0)
		if err != nil {
			unreadable[spec.RelPath] = err
			continue
		}
		for _, key := range keys {
			owners[key]++
			if shape, ok := responses[key.key]; ok {
				shapes[key] = shape
			}
			operations[spec.RelPath] = append(operations[spec.RelPath], key)
		}
	}
	declarations := map[reviewOperation][]domain.InferredDepInfo{}
	byOperation := map[reviewOperation][]domain.InferredDepInfo{}
	for _, d := range found.Dependencies {
		if d.Source == "tessera.yaml" && d.OperationKey != "" && d.OperationKey != "*" {
			key := reviewOperation{d.Producer, d.OperationKey}
			declarations[key] = append(declarations[key], d)
		}
	}
	reads := map[string]discovery.ResponseRead{}
	for _, d := range found.SourceCalls() {
		key := reviewOperation{d.Producer, d.OperationKey}
		byOperation[key] = append(byOperation[key], d)
		// A possible source read never narrows a consumer's declared projection.
		read, ok := found.ResponseReads[d.Evidence]
		if ok && d.Source == "code:http" && owners[key] == 1 && shapes[key].Fields[read.Field] && safeContextHit(contextHit{Producer: key.service, Call: read.Location, Operation: key.key}) {
			reads[d.Evidence] = read
		}
	}
	return reviewCallerIndex{
		reads: reads, registrations: found.RouteLocations, matches: found.RouteMatches,
		routes: discovery.NewRouteIndex(found), declarations: declarations,
		owners: owners, operations: operations, unreadable: unreadable, byOperation: byOperation,
	}
}

func (r *reviewReport) matchCallers(idx *reviewCallerIndex) {
	for i := range r.Files {
		f := &r.Files[i]
		if f.Diff == nil || !f.Diff.IsBreaking {
			continue
		}
		f.reads = idx.reads
		path := filepath.ToSlash(f.beforeName)
		if err := idx.unreadable[path]; err != nil {
			f.callerIncomplete = true
			f.CallerNote = fmt.Sprintf("Cannot match callers to the base contract %q. %s", path, err)
			continue
		}
		if len(idx.operations[path]) == 0 {
			f.callerIncomplete = true
			f.CallerNote = "Discovery could not identify operations for this contract in the base revision."
			continue
		}
		affected := map[string]bool{}
		removed := false
		for _, ch := range f.Diff.Changes {
			if ch.Severity != domain.SeverityBreaking {
				continue
			}
			removed = removed || ch.Code == "CONTRACT_REMOVED"
			affected[ch.Operation] = true
			for _, op := range ch.AffectedOperations {
				affected[op] = true
			}
		}
		for _, op := range idx.operations[path] {
			if !removed && !affected[op.key] {
				continue
			}
			if idx.owners[op] != 1 {
				f.callerIncomplete = true
				f.CallerNote = "Skipped operations with more than one matching interface."
				continue
			}
			f.Callers = append(f.Callers, idx.byOperation[op]...)
			f.declarations = append(f.declarations, idx.declarations[op]...)
		}
		if len(f.Callers) == 0 && f.CallerNote == "" {
			f.CallerNote = "No matching call sites found. Check other repositories and live traffic."
		}
		slices.SortFunc(f.Callers, func(a, b domain.InferredDepInfo) int {
			return cmp.Or(cmp.Compare(a.OperationKey, b.OperationKey), cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.Evidence, b.Evidence))
		})
	}
}

func (f reviewFile) printCallers(w io.Writer) {
	const limit = 20
	if len(f.Callers) > 0 {
		fmt.Fprintf(w, "  Possible callers in the base revision (%d)\n", len(f.Callers))
		for _, d := range f.Callers[:min(len(f.Callers), limit)] {
			fmt.Fprintf(w, "    %s -> %s  %s  %s\n", d.Consumer, d.Producer, d.OperationKey, d.Evidence)
		}
		if n := len(f.Callers) - limit; n > 0 {
			fmt.Fprintf(w, "    %d more. Use --format json for every match.\n", n)
		}
	}
	if f.CallerNote != "" {
		fmt.Fprintf(w, "  %s\n", f.CallerNote)
	}
}
