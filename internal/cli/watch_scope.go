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
	report, err := idx.watchComparison(ctx, dir, base, head)
	if err != nil {
		return watchPreview{}, err
	}
	return idx.watchResults(report, rules), nil
}

// Resolve and scan once. In particular, a watch and its negative control
// must be assessed against exactly the same revisions and source evidence.
func (idx *reviewCallerIndex) watchComparison(ctx context.Context, dir, base, head string) (*reviewReport, error) {
	report, err := reviewRange(ctx, dir, base, head)
	if err != nil {
		return nil, err
	}
	report.freeze = true
	report.candidate = &reviewCallerIndex{}
	idx.annotate(ctx, dir, report, true)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return report, nil
}

func (idx *reviewCallerIndex) watchResults(report *reviewReport, rules []operationWatch) watchPreview {
	results := make([]watchResult, len(rules))
	var additions map[reviewOperation]bool
	for i, rule := range rules {
		results[i] = watchResult{Watch: rule, Status: "incomplete", Signal: "incomplete", Callers: []string{}, Reasons: []string{"Could not verify this operation and its files against the Git comparison. Check the provider, tracked files and scan coverage."}}
		if idx.commit != report.BaseCommit || report.RouteScan == nil || report.RouteScan.Error != "" {
			continue
		}
		before, oldOK := idx.watchScope(rule)
		after, newOK := report.candidate.watchScope(rule)
		if !oldOK && !newOK {
			continue
		}
		key := reviewOperation{rule.Service, rule.Operation}
		rule.ambiguousWire = rule.SpecPath != "" && idx.owners[key] > 1
		rule.registrationOperation = before
		if !oldOK {
			rule.registrationOperation = after
			if after != "" && idx.registrations[rule.Service][after] == "" {
				if additions == nil {
					additions = idx.watchAdditions(report.candidate)
				}
				rule.registrationAdded = additions[reviewOperation{rule.Service, after}]
			}
		}
		baseEvidence := oldOK || idx.ownsBaseOperation(report, rule)
		results[i] = evaluateWatch(report, rule, baseEvidence, idx.byOperation[key])
		if results[i].Callers == nil {
			results[i].Callers = []string{}
		}
		if results[i].Reasons == nil {
			results[i].Reasons = []string{}
		}
	}
	out := watchPreview{BaseCommit: report.BaseCommit, HeadCommit: report.HeadCommit, Results: results}
	out.Notifications = watchMessages(out)
	return out
}

// A new version can reuse an existing service and operation key without
// inheriting its callers. Check the exact original file, following only
// renames recorded by Git. Registration files can move independently.
func (idx *reviewCallerIndex) ownsBaseOperation(report *reviewReport, rule operationWatch) bool {
	if rule.SpecPath == "" {
		file, _ := routeLocation(idx.registrations[rule.Service][rule.Operation])
		return watchPathMatches(report, file, rule.RegistrationFile)
	}
	key := reviewOperation{rule.Service, rule.Operation}
	if slices.Contains(idx.operations[rule.SpecPath], key) {
		return true
	}
	return slices.ContainsFunc(report.edits, func(e gitEdit) bool {
		return e.name == rule.SpecPath && e.name != e.oldName && slices.Contains(idx.operations[e.oldName], key)
	})
}
