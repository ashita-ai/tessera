package localreview

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

// Only re-read packages with a changed Go file and a registration on both
// sides. Never build or execute the checkout. The comparison of source
// branches is advisory, independent of the contract verdict.
func (r *Report) compareErrorBranches(ctx context.Context, dir string, tree fs.FS, base *reviewCallerIndex, current *discovery.AutoDetectResult, target *discovery.RouteIndex) {
	dirs := map[string]bool{}
	for _, e := range r.edits {
		for _, name := range []string{e.oldName, e.name} {
			if path.Ext(name) == ".go" && !strings.HasSuffix(name, "_test.go") && validImpactFile(name) {
				dirs[path.Dir(name)] = true
			}
		}
	}
	if len(dirs) == 0 {
		return
	}
	include := func(name string) bool { return path.Ext(name) == ".go" && dirs[path.Dir(name)] }
	locations := func(services map[string]map[string]string) []string {
		var out []string
		for _, routes := range services {
			for _, loc := range routes {
				if name, _ := routeLocation(loc); include(name) {
					out = append(out, loc)
				}
			}
		}
		return out
	}
	old, newLocs := locations(base.registrations), locations(current.RouteLocations)
	if len(old) == 0 || len(newLocs) == 0 {
		return
	}
	scan := r.RouteScan
	var before map[string]discovery.GoHandlerChecks
	if err := withSelectedSnapshot(ctx, dir, r.BaseCommit, include, func(baseTree fs.FS) error {
		_, before = discovery.GoRouteChecks(baseTree, old)
		return ctx.Err()
	}); err != nil {
		scan.BranchesSkipped = true
		return
	}
	_, after := discovery.GoRouteChecks(tree, newLocs)
	changes, count := base.routes.ErrorBranchChanges(target, before, after)
	scan.HandlersCompared = count
	for _, change := range changes {
		if !safeContextHit(ContextHit{Producer: change.ServiceName, Operation: change.Route, Registration: change.Location, SpecPath: change.SpecPath}) ||
			!validImpactFile(change.File) || change.Operation != "" && !safeContextHit(ContextHit{Producer: change.ServiceName, Operation: change.Operation}) {
			scan.BranchesSkipped = true
			continue
		}
		change.Callers = slices.DeleteFunc(slices.Clone(change.Callers), func(d domain.InferredDepInfo) bool {
			safe := safeContextHit(ContextHit{Producer: d.Producer, Operation: d.OperationKey, Consumer: d.Consumer, Call: d.Evidence})
			scan.BranchesSkipped = scan.BranchesSkipped || !safe
			return !safe
		})
		scan.Branches = append(scan.Branches, change)
	}
}

func branchRule(c discovery.ErrorBranchChange) (string, string) {
	switch {
	case c.Before == nil:
		return "GO_ERROR_BRANCH_ADDED", fmt.Sprintf("New branch for %s passes %d to %s.", c.After.Error, c.After.Status, c.After.Writer)
	case c.After == nil:
		return "GO_ERROR_BRANCH_NOT_FOUND", fmt.Sprintf("Could no longer locate the branch for %s passing %d to %s.", c.Before.Error, c.Before.Status, c.Before.Writer)
	default:
		return "GO_ERROR_STATUS_CHANGED", fmt.Sprintf("Branch for %s changes the status argument from %d to %d.", c.Before.Error, c.Before.Status, c.After.Status)
	}
}

func (b *Brief) errorBranch(c discovery.ErrorBranchChange, watch *WatchArguments) {
	rule, summary := branchRule(c)
	operation := cmp.Or(c.Operation, c.Route)
	ev := BriefEvidence{Kind: "error_branch", Producer: c.ServiceName, Operation: operation, Registration: c.Location}
	old, now := "", ""
	if prev := c.Before; prev != nil {
		ev.Base = fmt.Sprintf("%s:%d", c.File, prev.Line)
		ev.Symbol = prev.Error
		old = strconv.Itoa(prev.Status)
	}
	if next := c.After; next != nil {
		ev.Target = fmt.Sprintf("%s:%d", c.File, next.Line)
		ev.Symbol = next.Error
		now = strconv.Itoa(next.Status)
	}
	f := BriefFinding{
		priority: advisory, Kind: "http_route", Rule: rule, Path: cmp.Or(ev.Target, ev.Base), Operation: operation, Watch: watch, Summary: summary,
		Action: "Verify the error can occur and the writer uses this status. In isolation test refusal, side effects and a permitted control. Source syntax alone cannot establish enforcement.",
	}
	b.evidence(&f, ev)
	b.routeCallers(&f, c.Callers, c.Location, nil)
	b.add(f, c.ServiceName, c.Route, ev.Symbol, old, now)
}
