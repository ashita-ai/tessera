package coordinator

import (
	"cmp"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// CheckBrief projects an existing dry run. The token binds the full result,
// including the consumers, requirements and changes beyond the samples.
type CheckBrief struct {
	ServiceID     string             `json:"service_id"`
	Service       string             `json:"service_name"`
	Token         string             `json:"check_token"`
	Safe          bool               `json:"safe_to_ship"`
	Proposal      bool               `json:"requires_proposal"`
	ChangeType    domain.ChangeType  `json:"change_type"`
	Summary       string             `json:"summary"`
	Missing       []string           `json:"missing_baselines,omitempty"`
	Gaps          []string           `json:"coverage_gaps,omitempty"`
	Interfaces    []ReleaseInterface `json:"interfaces"`
	Breaking      int                `json:"breaking_changes"`
	Findings      []CheckFinding     `json:"findings,omitempty"`
	MoreFindings  int                `json:"omitted_findings,omitempty"`
	Blocking      int                `json:"blocking_consumers"`
	Signed        int                `json:"signed_conditions"`
	Consumers     []CheckConsumer    `json:"consumers,omitempty"`
	MoreConsumers int                `json:"omitted_consumers,omitempty"`
	Evidence      *ReleaseEvidence   `json:"evidence,omitempty"`
}

type CheckFinding struct {
	Interface string                `json:"interface"`
	Code      string                `json:"code"`
	Severity  domain.ChangeSeverity `json:"severity"`
	Operation string                `json:"operation,omitempty"`
	Direction string                `json:"direction,omitempty"`
	Field     string                `json:"field,omitempty"`
}

type CheckConsumer struct {
	ID             string   `json:"consumer_id"`
	Name           string   `json:"consumer"`
	TeamID         string   `json:"owner_team_id,omitempty"`
	Team           string   `json:"owner_team_name,omitempty"`
	Blocking       bool     `json:"blocking"`
	Sources        []string `json:"sources,omitempty"`
	Conditions     int      `json:"conditions,omitempty"`
	Signed         int      `json:"signed_conditions,omitempty"`
	Migrations     int      `json:"migration_steps,omitempty"`
	FirstOperation string   `json:"first_operation,omitempty"`
}

func (r CheckResult) Brief() CheckBrief {
	b := CheckBrief{ServiceID: r.ServiceID, Service: r.ServiceName, Token: r.CheckToken, Safe: r.SafeToShip, Proposal: r.RequiresProposal,
		ChangeType: r.ChangeType, Summary: r.Summary, Missing: r.MissingBaselines, Gaps: r.CoverageGaps, Interfaces: r.CheckedInterfaces}
	const limit = 5
	// Keep stable submission order within a tier. Treat unrecognized
	// severities as warnings for ranking without changing their label.
	var ranked [3][]CheckFinding
	total := 0
	for _, ch := range r.Changes {
		for _, f := range ch.Diff.Changes {
			total++
			tier := 1
			switch f.Severity {
			case domain.SeverityBreaking:
				b.Breaking++
				tier = 0
			case domain.SeverityInfo:
				tier = 2
			}
			if len(ranked[tier]) < limit {
				ranked[tier] = append(ranked[tier], CheckFinding{Interface: ch.InterfaceName, Code: f.Code, Severity: f.Severity, Operation: f.Operation, Direction: f.Direction, Field: f.FieldPath})
			}
		}
	}
	for _, tier := range ranked {
		b.Findings = append(b.Findings, tier[:min(len(tier), limit-len(b.Findings))]...)
	}
	b.MoreFindings = total - len(b.Findings)
	for _, a := range r.AffectedServices {
		c := CheckConsumer{ID: a.ServiceID, Name: a.ServiceName, TeamID: a.OwnerTeamID, Team: a.OwnerTeamName, Blocking: a.Blocking,
			Sources: a.DependencySources, Conditions: len(a.Requirements), Migrations: len(a.MigrationSteps)}
		if len(a.AffectedOperations) > 0 {
			c.FirstOperation = a.AffectedOperations[0]
		}
		for _, rule := range a.Requirements {
			if rule.Trigger.Signed() {
				c.Signed++
			}
		}
		b.Signed += c.Signed
		if c.Blocking {
			b.Blocking++
		}
		b.Consumers = append(b.Consumers, c)
	}
	slices.SortStableFunc(b.Consumers, func(a, d CheckConsumer) int {
		if a.Blocking != d.Blocking {
			if a.Blocking {
				return -1
			}
			return 1
		}
		return cmp.Compare(d.Signed, a.Signed)
	})
	if len(b.Consumers) > limit {
		b.MoreConsumers = len(b.Consumers) - limit
		b.Consumers = b.Consumers[:limit]
	}
	if r.Evidence != nil {
		e := *r.Evidence
		if len(e.Rows) > limit {
			e.OmittedRows += len(e.Rows) - limit
			e.Rows = e.Rows[:limit]
		}
		b.Evidence = &e
	}
	return b
}
