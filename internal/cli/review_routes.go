package cli

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// Source discovery can miss dynamic registrations. Keep these findings
// separate from verified compatibility changes and the breaking exit code.
type reviewRouteScan struct {
	watches        map[reviewOperation]*watchArguments
	editedCallers  []discovery.RouteCallers
	skippedCallers bool
	Commit         string                   `json:"commit"`
	Summary        string                   `json:"summary"`
	Removed        []discovery.RouteRemoval `json:"removed"`
	Error          string                   `json:"error,omitempty"`
}

func newReviewRouteScan(commit string) *reviewRouteScan {
	return &reviewRouteScan{
		Commit:  commit,
		Summary: "Previously registered HTTP routes missing from tracked source. Verify service renames, dynamic routes and moved handlers before updating callers.",
		Removed: []discovery.RouteRemoval{},
	}
}

func (scan *reviewRouteScan) compare(ctx context.Context, dir, head string, base *discovery.RouteIndex, candidate *reviewCallerIndex, edits gitEdits) error {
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
		return ctx.Err()
	}
	if head != "" {
		return withReviewSnapshot(ctx, dir, head, compare)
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

func (scan *reviewRouteScan) print(w io.Writer) {
	if scan.Error != "" {
		fmt.Fprintf(w, "HTTP route check failed. %s\n", scan.Error)
		return
	}
	if len(scan.Removed) == 0 {
		fmt.Fprintln(w, "No missing HTTP registrations detected.")
		return
	}
	fmt.Fprintf(w, "HTTP route advisory against %.12s (%d). %s\n", scan.Commit, len(scan.Removed), scan.Summary)
	const limit = 20
	for i, r := range scan.Removed {
		if i == limit {
			fmt.Fprintln(w, "  Use --format json for every route and caller.")
			break
		}
		fmt.Fprintf(w, "  %s  %s  %s\n", r.ServiceName, r.Route, r.Location)
		if r.SpecPath != "" {
			fmt.Fprintf(w, "    Documented in %s as %s\n", r.SpecPath, r.Operation)
		}
		if r.Guidance != "" {
			fmt.Fprintf(w, "    %s\n", r.Guidance)
		}
		for _, location := range r.TestReferences {
			fmt.Fprintf(w, "    Changed test file mentions this method and path at %s. Check the assertion.\n", location)
		}
		for j, p := range r.Probes {
			if j == 5 {
				fmt.Fprintf(w, "    %d more probe references. Use --format json for all matches.\n", len(r.Probes)-j)
				break
			}
			if p.Chart != "" {
				fmt.Fprintf(w, "    Possible %s in Helm chart %s  %s  Render the chart to verify.\n", p.Kind, p.Chart, p.Location)
				continue
			}
			target := p.Workload
			if p.Namespace != "" {
				target = p.Namespace + "/" + target
			}
			fmt.Fprintf(w, "    Current %s in %s  %s\n", p.Kind, target, p.Location)
		}
		for j, c := range r.Callers {
			if j == 5 {
				fmt.Fprintf(w, "    %d more call sites. Use --format json for all matches.\n", len(r.Callers)-j)
				break
			}
			fmt.Fprintf(w, "    Possible caller %s  %s\n", c.Consumer, c.Evidence)
		}
	}
}
