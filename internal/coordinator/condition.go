package coordinator

import (
	"cmp"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Index each diff once. A finding on another operation cannot trigger
// operation review. An unscoped edit (including SPEC_UPDATED) cannot
// establish independence, so it must preserve the consumer's veto.
type changeScope struct {
	iface, name string
	all         bool
	operations  map[string]bool
}

func indexChanges(changes []domain.InterfaceChange) []changeScope {
	var scopes []changeScope
	for _, ch := range changes {
		if ch.InterfaceID == "" || len(ch.Diff.Changes) == 0 {
			continue
		}
		s := changeScope{iface: ch.InterfaceID, name: ch.InterfaceName, operations: map[string]bool{}}
		for _, d := range ch.Diff.Changes {
			if d.Operation == "" && len(d.AffectedOperations) == 0 {
				s.all = true
				break
			}
			if d.Operation != "" {
				s.operations[d.Operation] = true
			}
			for _, op := range d.AffectedOperations {
				s.operations[op] = true
			}
		}
		scopes = append(scopes, s)
	}
	return scopes
}

func (s changeScope) includes(op string) bool {
	return s.all || s.operations[op]
}

// Match a condition against its original, explicitly scoped declaration.
// Inferred matches and projection filtering cannot broaden or retire it.
func reviewRequirements(deps []domain.ServiceDependency, changes []changeScope) map[string][]domain.ReviewRequirement {
	scopes := make(map[string]changeScope, len(changes))
	for _, ch := range changes {
		scopes[ch.iface] = ch
	}
	out := map[string][]domain.ReviewRequirement{}
	for _, dep := range deps {
		rule := dep.ReleaseCondition
		if rule == nil {
			continue
		}
		ch, ok := scopes[dep.InterfaceID]
		if !ok || (!rule.Trigger.InterfaceWide() && !ch.includes(dep.OperationKey)) {
			continue
		}
		fields := slices.Clone(dep.UsedFields)
		slices.Sort(fields)
		out[dep.ConsumerServiceID] = append(out[dep.ConsumerServiceID], domain.ReviewRequirement{
			ReleaseCondition: *rule, DependencyID: dep.ID, InterfaceID: dep.InterfaceID, InterfaceName: ch.name,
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
	return slices.EqualFunc(a, b, sameRequirement)
}

func sameRequirement(x, y domain.ReviewRequirement) bool {
	return x.ReleaseCondition == y.ReleaseCondition && x.DependencyID == y.DependencyID && x.InterfaceID == y.InterfaceID &&
		x.InterfaceName == y.InterfaceName && x.Operation == y.Operation && slices.Equal(x.UsedFields, y.UsedFields)
}

func requirementStep(req domain.ReviewRequirement) domain.MigrationStep {
	message := "The consumer requires review for changes to " + req.Operation + " or changes without operation scope."
	if req.Trigger.InterfaceWide() {
		message = "The consumer requires review for every change to " + req.InterfaceName + "."
	}
	return domain.MigrationStep{InterfaceName: req.InterfaceName, Operation: req.Operation, Code: "CONSUMER_REVIEW",
		Path: req.Operation, Message: message, Action: "Run the consumer's checks against the proposed contract and confirm the result before approving."}
}
