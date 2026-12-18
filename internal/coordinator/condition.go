package coordinator

import (
	"cmp"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// A finding scoped to another operation does not trigger operation review.
// An interface-wide or unscoped edit (including SPEC_UPDATED) cannot establish
// independence. Preserve the consumer's veto in that case.
func conditionMatches(trigger domain.ReleaseTrigger, operation string, changes []domain.DiffChange) bool {
	for _, ch := range changes {
		if trigger == domain.ReviewInterface || ch.Operation == operation || slices.Contains(ch.AffectedOperations, operation) ||
			(ch.Operation == "" && len(ch.AffectedOperations) == 0) {
			return true
		}
	}
	return false
}

// Match a condition against its original, explicitly scoped declaration.
// Inferred matches and projection filtering cannot broaden or retire it.
func reviewRequirements(deps []domain.ServiceDependency, changes []domain.InterfaceChange) map[string][]domain.ReviewRequirement {
	scopes := make(map[string]domain.InterfaceChange, len(changes))
	for _, ch := range changes {
		if ch.InterfaceID != "" && len(ch.Diff.Changes) > 0 {
			scopes[ch.InterfaceID] = ch
		}
	}
	out := map[string][]domain.ReviewRequirement{}
	for _, dep := range deps {
		rule := dep.ReleaseCondition
		if rule == nil {
			continue
		}
		ch, ok := scopes[dep.InterfaceID]
		if !ok || !conditionMatches(rule.Trigger, dep.OperationKey, ch.Diff.Changes) {
			continue
		}
		fields := slices.Clone(dep.UsedFields)
		slices.Sort(fields)
		out[dep.ConsumerServiceID] = append(out[dep.ConsumerServiceID], domain.ReviewRequirement{
			ReleaseCondition: *rule, DependencyID: dep.ID, InterfaceID: dep.InterfaceID, InterfaceName: ch.InterfaceName,
			Operation: dep.OperationKey, UsedFields: slices.Compact(fields),
		})
	}
	for _, rs := range out {
		slices.SortFunc(rs, func(a, b domain.ReviewRequirement) int {
			return cmp.Or(cmp.Compare(a.InterfaceID, b.InterfaceID), cmp.Compare(a.Operation, b.Operation), cmp.Compare(a.ID, b.ID))
		})
	}
	return out
}

func sameRequirements(a, b []domain.ReviewRequirement) bool {
	return slices.EqualFunc(a, b, func(x, y domain.ReviewRequirement) bool {
		return x.ReleaseCondition == y.ReleaseCondition && x.DependencyID == y.DependencyID && x.InterfaceID == y.InterfaceID &&
			x.InterfaceName == y.InterfaceName && x.Operation == y.Operation && slices.Equal(x.UsedFields, y.UsedFields)
	})
}

func requirementStep(req domain.ReviewRequirement) domain.MigrationStep {
	message := "The consumer requires review for changes to " + req.Operation + " or changes without operation scope."
	if req.Trigger == domain.ReviewInterface {
		message = "The consumer requires review for every change to " + req.InterfaceName + "."
	}
	return domain.MigrationStep{InterfaceName: req.InterfaceName, Operation: req.Operation, Code: "CONSUMER_REVIEW",
		Path: req.Operation, Message: message, Action: "Run the consumer's checks against the proposed contract and confirm the result before approving."}
}
