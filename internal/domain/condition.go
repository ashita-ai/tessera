package domain

// ReleaseCondition is an explicit request by the consumer to review future
// changes even when normal compatibility checks would permit publication.
// Its ID changes whenever a team replaces or re-enables the condition.
type ReleaseCondition struct {
	ID      string         `json:"id"`
	Trigger ReleaseTrigger `json:"trigger"`
}

type ReleaseTrigger string

const (
	ReviewOperation ReleaseTrigger = "operation_change"
	ReviewInterface ReleaseTrigger = "interface_change"
)

func (t ReleaseTrigger) Valid() bool { return t == ReviewOperation || t == ReviewInterface }

// ReviewRequirement freezes the scope at proposal time. Consumers may hold
// several independent conditions across operations on the same producer.
type ReviewRequirement struct {
	ReleaseCondition
	DependencyID  string   `json:"dependency_id"`
	InterfaceID   string   `json:"interface_id"`
	InterfaceName string   `json:"interface_name"`
	Operation     string   `json:"operation"`
	UsedFields    []string `json:"used_fields,omitempty"`
}
