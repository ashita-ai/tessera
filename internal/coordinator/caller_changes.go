package coordinator

import "github.com/ashita-ai/tessera/internal/domain"

// CallerChanges compares two snapshots for the same contract transition.
// Count distinct links by consumer, interface and operation. A single
// service can acquire a new link without changing its release obligations.
type CallerChanges struct {
	BreakingCoverage     *BreakingCoverage `json:"breaking_coverage,omitempty"`
	Agreements           *CallerAgreements `json:"agreements,omitempty"`
	IncludesAdditions    bool              `json:"includes_additions"`
	ReviewedLinks        int               `json:"reviewed_links"`
	CurrentLinks         int               `json:"current_links"`
	ObservedOperations   int               `json:"observed_operations"`
	NewLinks             int               `json:"new_links"`
	IncreasedUnconfirmed int               `json:"increased_unconfirmed"`
	Incomparable         int               `json:"incomparable"`
	Example              *CallerChange     `json:"example,omitempty"`
	Changes              []CallerChange    `json:"-"`
}

type CallerChange struct {
	Kind        string `json:"kind"`
	InterfaceID string `json:"interface_id"`
	Operation   string `json:"operation"`
	ConsumerID  string `json:"consumer_id,omitempty"`
	Consumer    string `json:"consumer,omitempty"`
	Source      string `json:"source,omitempty"`
	TraceLinked bool   `json:"trace_linked,omitempty"`
	Before      int64  `json:"before_unconfirmed,omitempty"`
	Now         int64  `json:"current_unconfirmed,omitempty"`
}

func (c *CallerChanges) Stable() bool {
	return c != nil && c.NewLinks == 0 && c.IncreasedUnconfirmed == 0 && c.Incomparable == 0
}

type callerLink struct{ consumer, iface, op string }

// ActiveSpecificCaller requires both a resolved operation and active
// evidence. A telemetry row without calls cannot identify a sender.
func (r EvidenceRow) ActiveSpecificCaller() bool {
	_, ok := activeLink(r)
	return ok
}

func activeLink(r EvidenceRow) (callerLink, bool) {
	if r.Status != domain.DepActive || r.Source == string(domain.SourceOTLP) && r.ObservedCalls <= 0 || r.ConsumerID == "" || r.InterfaceID == "" || r.Operation == "" || r.Operation == "*" ||
		(r.Match != "exact" && r.Match != "route_template") {
		return callerLink{}, false
	}
	return callerLink{r.ConsumerID, r.InterfaceID, r.Operation}, true
}

// Older receipts did not partition observations. Do not assume that their
// unconfirmed counts were zero or equal to the entire server total.
func splitKnown(r EvidenceRow) bool {
	return r.LinkedServerSpans >= 0 && r.UnconfirmedServerSpans >= 0 && r.ObservedCalls-r.LinkedServerSpans == r.UnconfirmedServerSpans
}

func compareCallers(reviewed, current ReleaseEvidence) *CallerChanges {
	result := &CallerChanges{IncludesAdditions: true}
	known := map[callerLink]bool{}
	baseline := map[operationScope]EvidenceRow{}
	for _, r := range reviewed.Rows {
		if k, ok := activeLink(r); ok {
			known[k] = true
		} else if r.Source == "server" {
			baseline[operationScope{r.InterfaceID, r.Operation}] = r
		}
	}
	result.ReviewedLinks = len(known)
	result.Agreements = callerAgreements(current, known)
	// Rows are sorted by the evidence builder. Keep that order for a
	// deterministic first example, even with several sources for one link.
	seen := map[callerLink]int{}
	for _, r := range current.Rows {
		if k, ok := activeLink(r); ok {
			index, exists := seen[k]
			if !exists {
				index = len(result.Changes)
				seen[k] = index
				if !known[k] {
					result.NewLinks++
					result.Changes = append(result.Changes, CallerChange{Kind: "new_link", InterfaceID: r.InterfaceID, Operation: r.Operation, ConsumerID: r.ConsumerID, Consumer: r.Consumer, Source: r.Source})
				}
			}
			if !known[k] && r.LinkedServerSpans > 0 {
				result.Changes[index].Source = r.Source
				result.Changes[index].TraceLinked = true
			}
		}
		if r.Source != "server" {
			continue
		}
		result.ObservedOperations++
		before := baseline[operationScope{r.InterfaceID, r.Operation}]
		change := CallerChange{InterfaceID: r.InterfaceID, Operation: r.Operation}
		switch {
		case !splitKnown(before) || !splitKnown(r):
			result.Incomparable++
			change.Kind = "missing_span_split"
		case r.UnconfirmedServerSpans > before.UnconfirmedServerSpans:
			result.IncreasedUnconfirmed++
			change.Kind = "unconfirmed_increased"
			change.Before, change.Now = before.UnconfirmedServerSpans, r.UnconfirmedServerSpans
		default:
			continue
		}
		result.Changes = append(result.Changes, change)
	}
	result.CurrentLinks = len(seen)
	if len(result.Changes) > 0 {
		result.Example = &result.Changes[0]
	}
	return result
}
