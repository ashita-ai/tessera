package localreview

import (
	"cmp"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// The local investigation never sends the operation or draft to a server.
// Return an explicit next call, bound to a single active operation when possible.
type PlanReview struct {
	Preview        *PreviewArguments `json:"preview_arguments,omitempty"`
	Inspect        *InspectArguments `json:"inspect_arguments,omitempty"`
	ConditionCount *int              `json:"registered_conditions,omitempty"`
	Conditions     []PlanCondition   `json:"conditions,omitempty"`
}

type PreviewArguments struct {
	Service   string `json:"service"`
	Interface string `json:"interface_id"`
	Contract  string `json:"expected_contract_id"`
	Operation string `json:"operation"`
}

type InspectArguments struct {
	Service   string `json:"service"`
	Section   string `json:"section"`
	Operation string `json:"operation_filter"`
}

type PlanCondition struct {
	Consumer  string                `json:"consumer"`
	Operation string                `json:"operation"`
	ID        string                `json:"condition_id"`
	Trigger   domain.ReleaseTrigger `json:"trigger"`
}

type serverInterfaces []struct {
	Interface string   `json:"interface_id"`
	Contract  string   `json:"active_contract_id"`
	Keys      []string `json:"operation_keys"`
}

type serverDependencies struct {
	Producer     string                     `json:"producer_service_id"`
	Dependencies []domain.ServiceDependency `json:"dependencies"`
	Active       serverInterfaces           `json:"active_interfaces"`
}

func serverID(id string) bool {
	return len(id) <= 128 && contextName.MatchString(id)
}

// Scope the handoff independently of consumer matches. A declaration on
// one interface cannot establish which one a local file implements.
func (d serverDependencies) review(t *PlanTarget) string {
	id := d.Producer
	if !serverID(id) || t.Operation == "*" || sanitizeServerOp(t.Operation) != t.Operation {
		return "Could not safely identify a shared operation. Inspect the service before checking a release."
	}
	t.PlanReview = &PlanReview{Inspect: &InspectArguments{Service: id, Section: "operations", Operation: t.Operation}}
	if d.Active == nil {
		return "The server did not confirm active operation keys. Inspect the service for release conditions."
	}
	var match *PreviewArguments
	for _, a := range d.Active {
		if !serverID(a.Interface) || !serverID(a.Contract) || a.Keys == nil {
			return "The active operation list is incomplete. Inspect the service for release conditions."
		}
		for _, key := range a.Keys {
			if key != t.Operation {
				continue
			}
			if match != nil {
				return "Multiple active declarations match this operation. Select the intended interface before previewing release conditions."
			}
			match = &PreviewArguments{Service: id, Interface: a.Interface, Contract: a.Contract, Operation: key}
		}
	}
	if match == nil {
		return "No active contract matched the local operation. Check the environment, key and baseline."
	}
	t.Inspect, t.Preview = nil, match
	for _, dep := range d.Dependencies {
		rule := dep.ReleaseCondition
		if rule == nil || dep.Source != domain.SourceDeclared || dep.Status != domain.DepActive || dep.InterfaceID != match.Interface {
			continue
		}
		if !rule.Trigger.Valid() || !serverID(rule.ID) || !serverID(dep.ConsumerServiceName) || dep.OperationKey == "" ||
			sanitizeServerOp(dep.OperationKey) != dep.OperationKey || dep.ProducerServiceID != "" && dep.ProducerServiceID != id {
			t.Conditions = nil
			return "The server returned incomplete condition evidence. Preview this operation for the current requirements."
		}
		if rule.Trigger.InterfaceWide() || dep.OperationKey == t.Operation {
			t.Conditions = append(t.Conditions, PlanCondition{Consumer: dep.ConsumerServiceName, Operation: dep.OperationKey, ID: rule.ID, Trigger: rule.Trigger})
		}
	}
	slices.SortFunc(t.Conditions, func(a, b PlanCondition) int {
		return cmp.Or(cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.Operation, b.Operation), cmp.Compare(a.ID, b.ID))
	})
	n := len(t.Conditions)
	t.ConditionCount = &n
	return ""
}
