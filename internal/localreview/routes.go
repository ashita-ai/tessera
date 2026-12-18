package localreview

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// Source discovery can miss dynamic registrations. Keep these findings
// separate from verified compatibility changes and the breaking exit code.
type RouteScan struct {
	NewSDKRoutes      []NewSDKRoute                 `json:"new_sdk_routes,omitempty"`
	Branches          []discovery.ErrorBranchChange `json:"go_error_branches,omitempty"`
	HandlersCompared  int                           `json:"go_handlers_compared,omitempty"`
	BranchesSkipped   bool                          `json:"go_error_branches_skipped,omitempty"`
	NewCalls          []NewRouteCall                `json:"new_route_calls,omitempty"`
	skippedNewCalls   bool
	ResponsesCompared int                           `json:"response_maps_compared,omitempty"`
	Responses         []discovery.ResponseMapChange `json:"response_maps,omitempty"`
	watches           map[reviewOperation]*WatchArguments
	serverConsumers   map[reviewOperation][]ServerConsumer
	editedCallers     []discovery.RouteCallers
	skippedCallers    bool
	Commit            string                   `json:"commit"`
	Summary           string                   `json:"summary"`
	Removed           []discovery.RouteRemoval `json:"removed"`
	Error             string                   `json:"error,omitempty"`
}

func newReviewRouteScan(commit string) *RouteScan {
	return &RouteScan{
		Commit:  commit,
		Summary: "HTTP registrations and Go response keys compared in tracked source. Verify apparent removals against the handlers and callers.",
		Removed: []discovery.RouteRemoval{},
	}
}

type targetVisitor func(fs.FS, *discovery.AutoDetectResult)

func (r *Report) compareRoutes(ctx context.Context, dir string, base *reviewCallerIndex, visit targetVisitor) error {
	scan, head, candidate, edits := r.RouteScan, r.HeadCommit, r.candidate, r.edits
	project, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	compare := func(tree fs.FS) error {
		removed, current, err := base.routes.CompareRoutesFS(project, tree)
		if err != nil {
			return err
		}
		r.WireScan.linkCodecs(tree, current)
		r.WireScan.linkEmbeddedTags(ctx, tree)
		var target *discovery.RouteIndex
		if candidate != nil {
			*candidate = indexReviewCallers(current)
			target = candidate.routes
		} else {
			target = discovery.NewRouteIndex(current)
		}
		if len(removed) > 0 {
			annotateRouteMoves(ctx, dir, scan.Commit, tree, base.registrations, current.RouteLocations, removed)
			var files []string
			for _, e := range edits {
				if e.after != "" && validImpactFile(e.name) {
					files = append(files, e.name)
				}
			}
			discovery.AnnotateRouteTests(ctx, tree, removed, files)
		}
		scan.Removed = append(scan.Removed, removed...)
		r.compareErrorBranches(ctx, dir, tree, base, current, target)
		r.newRouteCalls(ctx, dir, base, target)
		scan.Responses, scan.ResponsesCompared = base.routes.ResponseChanges(current)
		for i := range scan.Responses {
			change := &scan.Responses[i]
			change.NewReads = slices.DeleteFunc(change.NewReads, func(read discovery.NewResponseRead) bool {
				return !safeResponseRead(read.Read) || !safeContextHit(ContextHit{Producer: change.ServiceName, Operation: change.Route, Consumer: read.Consumer, Call: read.Call, Declaration: read.Key.Location, Registration: read.Key.Encode, ServiceRoot: read.Key.Writer})
			})
		}
		scan.Responses = slices.DeleteFunc(scan.Responses, func(c discovery.ResponseMapChange) bool { return !c.WriterRisk() && len(c.NewReads) == 0 })
		if visit != nil && ctx.Err() == nil {
			visit(&contextTree{ctx: ctx, snapshot: tree}, current)
		}
		return ctx.Err()
	}
	if head != "" {
		return DiscoverySnapshot(ctx, dir, head, compare)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return err
	}
	defer root.Close()
	tree, err := trackedReviewSource(ctx, root)
	if err != nil {
		return err
	}
	return compare(tree)
}
