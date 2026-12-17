package localreview

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// Source discovery can miss dynamic registrations. Keep these findings
// separate from verified compatibility changes and the breaking exit code.
type RouteScan struct {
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
		Summary: "HTTP registrations and Go response maps compared in tracked source. Verify apparent removals against the handlers and callers.",
		Removed: []discovery.RouteRemoval{},
	}
}

func (scan *RouteScan) compare(ctx context.Context, dir, head string, base *discovery.RouteIndex, candidate *reviewCallerIndex, edits gitEdits) error {
	project, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	compare := func(tree fs.FS) error {
		removed, current, err := base.CompareRoutesFS(project, tree)
		if err != nil {
			return err
		}
		if candidate != nil {
			*candidate = indexReviewCallers(current)
		}
		if len(removed) > 0 {
			var files []string
			for _, e := range edits {
				if e.after != "" && validImpactFile(e.name) {
					files = append(files, e.name)
				}
			}
			discovery.AnnotateRouteTests(ctx, tree, removed, files)
		}
		scan.Removed = append(scan.Removed, removed...)
		scan.Responses, scan.ResponsesCompared = base.ResponseChanges(current)
		return ctx.Err()
	}
	if head != "" {
		return WithSnapshot(ctx, dir, head, compare)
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
