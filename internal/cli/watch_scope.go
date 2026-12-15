package cli

import (
	"context"
	"slices"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// Validate both the owner and exact operation. With multiple versions in a
// checkout the same method and path can be served by unrelated interfaces.
func (idx *reviewCallerIndex) watchScope(rule operationWatch) (string, bool) {
	key := reviewOperation{rule.Service, rule.Operation}
	if rule.SpecPath != "" && !slices.Contains(idx.operations[rule.SpecPath], key) {
		return "", false
	}
	if rule.RegistrationFile == "" {
		return "", true
	}
	if rule.SpecPath == "" {
		file, _ := routeLocation(idx.registrations[rule.Service][rule.Operation])
		return rule.Operation, file == rule.RegistrationFile
	}
	var registration string
	for _, match := range idx.matches {
		file, _ := routeLocation(match.Location)
		if match.ServiceName == rule.Service && match.Operation == rule.Operation && match.SpecPath == rule.SpecPath && file == rule.RegistrationFile {
			if registration != "" && registration != match.Route {
				return "", false
			}
			registration = match.Route
		}
	}
	return registration, registration != ""
}

// Reverse the removal comparison to recognize real additions. A moved
// handler or a path parameter rename keeps the same HTTP route.
func (idx *reviewCallerIndex) watchAdditions(candidate *reviewCallerIndex) map[reviewOperation]bool {
	base := &discovery.AutoDetectResult{RouteLocations: idx.registrations}
	added := map[reviewOperation]bool{}
	for _, route := range candidate.routes.MissingFrom(base) {
		added[reviewOperation{route.ServiceName, route.Route}] = true
	}
	return added
}

func (idx *reviewCallerIndex) previewWatches(ctx context.Context, dir, base, head string, rules []operationWatch) (watchPreview, error) {
	report, err := reviewRange(ctx, dir, base, head)
	if err != nil {
		return watchPreview{}, err
	}
	report.freeze = true
	report.candidate = &reviewCallerIndex{}
	idx.annotate(ctx, dir, report, true)
	if err := ctx.Err(); err != nil {
		return watchPreview{}, err
	}

	checked := slices.Clone(rules)
	verified := make([]bool, len(rules))
	var additions map[reviewOperation]bool
	for i, rule := range rules {
		if idx.commit != report.BaseCommit || report.RouteScan == nil || report.RouteScan.Error != "" {
			continue
		}
		before, oldOK := idx.watchScope(rule)
		after, newOK := report.candidate.watchScope(rule)
		checked[i].ambiguousWire = rule.SpecPath != "" && idx.owners[reviewOperation{rule.Service, rule.Operation}] > 1
		checked[i].registrationOperation = before
		if !oldOK && newOK {
			checked[i].registrationOperation = after
			if after != "" && idx.registrations[rule.Service][after] == "" {
				if additions == nil {
					additions = idx.watchAdditions(report.candidate)
				}
				checked[i].registrationAdded = additions[reviewOperation{rule.Service, after}]
			}
		}
		verified[i] = oldOK || newOK
	}
	results := evaluateWatches(report, checked)
	for i, result := range results {
		if !verified[i] {
			results[i] = watchResult{Watch: rules[i], Status: "incomplete", Reasons: []string{"Could not verify this operation and its files against the Git comparison. Check the provider, tracked files and scan coverage."}}
		} else if result.Status == "changed" && len(result.Callers) == 0 {
			key := reviewOperation{result.Watch.Service, result.Watch.Operation}
			if result.Watch.SpecPath == "" || idx.owners[key] == 1 {
				for _, dep := range idx.byOperation[key] {
					if dep.Consumer != "" && !slices.Contains(results[i].Callers, dep.Consumer) {
						results[i].Callers = append(results[i].Callers, dep.Consumer)
					}
					if len(results[i].Callers) == 10 {
						break
					}
				}
				slices.Sort(results[i].Callers)
			}
		}
		if results[i].Callers == nil {
			results[i].Callers = []string{}
		}
		if results[i].Reasons == nil {
			results[i].Reasons = []string{}
		}
	}
	out := watchPreview{BaseCommit: report.BaseCommit, HeadCommit: report.HeadCommit, Results: results}
	out.Notifications = watchMessages(out)
	return out, nil
}
