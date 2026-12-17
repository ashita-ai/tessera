package localreview

import (
	"context"
	"fmt"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// NewRouteCall describes two locations in the candidate. The base scan
// did not see this registration. Dynamic handlers can still serve it.
type NewRouteCall struct {
	Producer     string `json:"producer"`
	Operation    string `json:"operation"`
	Registration string `json:"registration"`
	Consumer     string `json:"consumer"`
	Call         string `json:"call"`
}

func (r *Report) newRouteCalls(ctx context.Context, dir string, base *reviewCallerIndex, target *discovery.RouteIndex) {
	edited := map[string]bool{}
	for _, e := range r.edits {
		if e.name == e.oldName && e.after != "" && e.before != e.after {
			edited[e.name] = true
		}
	}
	// A known move already has a two-sided finding and a watch on the
	// old operation. Keep its evidence and rollout guidance together.
	moves := map[reviewOperation]bool{}
	for _, route := range r.RouteScan.Removed {
		if m := route.PossibleMove; m != nil {
			moves[reviewOperation{route.ServiceName, m.Route}] = true
		}
	}
	var candidates []NewRouteCall
	lines := map[string][]int{}
	for _, route := range base.routes.AddedRouteCallers(target) {
		file, line := routeLocation(route.Location)
		op := reviewOperation{route.ServiceName, route.Route}
		if !edited[file] || moves[op] || base.owners[op] != 0 {
			continue
		}
		for _, d := range route.Callers {
			name, n := routeLocation(d.Evidence)
			if !edited[name] || name == file || d.OperationKey != route.Route {
				continue
			}
			if !safeContextHit(ContextHit{Producer: route.ServiceName, Operation: route.Route, Consumer: d.Consumer, Call: d.Evidence, Registration: route.Location}) {
				continue
			}
			lines[file] = append(lines[file], line)
			lines[name] = append(lines[name], n)
			candidates = append(candidates, NewRouteCall{route.ServiceName, route.Route, route.Location, d.Consumer, d.Evidence})
		}
	}
	if len(candidates) == 0 {
		return
	}
	changed, err := changedCallerLines(ctx, dir, r.BaseCommit, r.HeadCommit, lines, true)
	if err != nil {
		r.RouteScan.skippedNewCalls = true
		return
	}
	// One checked call site per operation and consumer keeps generated
	// repetitions from obscuring other deployment risks.
	type key struct{ producer, operation, consumer string }
	seen := map[key]bool{}
	for _, c := range candidates {
		k := key{c.Producer, c.Operation, c.Consumer}
		if changed[c.Registration] && changed[c.Call] && !seen[k] {
			r.RouteScan.NewCalls = append(r.RouteScan.NewCalls, c)
			seen[k] = true
		}
	}
}

func (b *Brief) newRouteCall(c NewRouteCall) {
	f := BriefFinding{priority: advisory, Kind: "http_route", Rule: "NEW_ROUTE_CALL", Path: c.Call, Operation: c.Operation,
		Summary: fmt.Sprintf("Updated %s calls %s on %s. Tessera found the registration only in the updated source.", c.Consumer, c.Operation, c.Producer),
		Action:  "Run the updated client against the previous server. Check routing and the response body. Verify a fallback or deploy the server first and test rollback."}
	if file, _ := routeLocation(c.Registration); watchPath(file) && watchLabel(c.Producer, 200) && watchLabel(c.Operation, 500) {
		f.Watch = &WatchArguments{Service: c.Producer, Operation: c.Operation}
	}
	b.evidence(&f, BriefEvidence{Kind: "candidate_call", Provenance: ProvenanceLocalStatic, Producer: c.Producer, Operation: c.Operation, Consumer: c.Consumer, CandidateCall: &c})
	b.add(f, c.Producer, c.Consumer)
}
