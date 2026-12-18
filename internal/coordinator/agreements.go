package coordinator

import (
	"cmp"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// CallerAgreements counts active, specific links in this transition.
// A condition identifies an obligation. Its satisfaction is a separate
// question checked by the publication or direct rollout gate.
type CallerAgreements struct {
	Declared    int               `json:"declared"`
	Conditioned int               `json:"conditioned"`
	Links       []CallerAgreement `json:"-"`
}

type CallerAgreement struct {
	ConsumerID    string   `json:"consumer_id"`
	Consumer      string   `json:"consumer,omitempty"`
	InterfaceID   string   `json:"interface_id"`
	Operation     string   `json:"operation"`
	Sources       []string `json:"sources"`
	DeclarationID string   `json:"declaration_id,omitempty"`
	ConditionID   string   `json:"condition_id,omitempty"`
	TraceLinked   bool     `json:"trace_linked,omitempty"`
	New           bool     `json:"new,omitempty"`
}

func callerAgreements(current ReleaseEvidence, reviewed map[callerLink]bool) *CallerAgreements {
	summary := &CallerAgreements{}
	positions := map[callerLink]int{}
	for _, row := range current.Rows {
		k, ok := activeLink(row)
		if !ok {
			continue
		}
		i, exists := positions[k]
		if !exists {
			i = len(summary.Links)
			positions[k] = i
			summary.Links = append(summary.Links, CallerAgreement{ConsumerID: k.consumer, Consumer: row.Consumer, InterfaceID: k.iface, Operation: k.op, New: reviewed != nil && !reviewed[k]})
		}
		link := &summary.Links[i]
		if !slices.Contains(link.Sources, row.Source) {
			link.Sources = append(link.Sources, row.Source)
		}
		if row.Source == string(domain.SourceOTLP) && row.LinkedServerSpans > 0 {
			link.TraceLinked = true
		}
		// An inferred projection can point to a declaration on a wildcard.
		// Only an exact declared link may supply this operation's condition.
		if row.Source == string(domain.SourceDeclared) && row.Match == "exact" && row.DependencyID != "" {
			if link.DeclarationID == "" || row.ConditionID != "" {
				link.DeclarationID = row.DependencyID
			}
			if row.ConditionID != "" {
				link.ConditionID = row.ConditionID
			}
		}
	}
	for _, v := range summary.Links {
		if v.DeclarationID != "" {
			summary.Declared++
		}
		if v.ConditionID != "" {
			summary.Conditioned++
		}
	}
	// Preserve the evidence builder's stable order within each group.
	slices.SortStableFunc(summary.Links, func(a, b CallerAgreement) int {
		return cmp.Compare(a.priority(), b.priority())
	})
	return summary
}

func (a CallerAgreement) priority() int {
	if a.DeclarationID == "" {
		return 0
	}
	if a.ConditionID == "" {
		return 1
	}
	return 2
}
