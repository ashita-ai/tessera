package coordinator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestCheckBriefKeepsDecisionAndRanksSamples(t *testing.T) {
	r := CheckResult{
		CheckToken: "token", RequiresProposal: true, ChangeType: domain.ChangeMajor,
		CheckedInterfaces: []CheckedInterface{{ReleaseInterface: ReleaseInterface{Name: "public"}}, {ReleaseInterface: ReleaseInterface{Name: "events"}}},
		Evidence:          &ReleaseEvidence{Rows: make([]EvidenceRow, 8), OmittedRows: 3},
		Changes: []domain.InterfaceChange{
			{InterfaceName: "public", RawSpec: "private", Diff: domain.DiffResult{Changes: []domain.DiffChange{
				{Severity: domain.SeverityInfo}, {Severity: "unknown"}, {Severity: domain.SeverityWarning},
			}}},
			{InterfaceName: "events", Diff: domain.DiffResult{Changes: []domain.DiffChange{
				{Severity: domain.SeverityBreaking, Code: "first"}, {Severity: domain.SeverityBreaking},
				{Severity: domain.SeverityInfo}, {Severity: domain.SeverityBreaking, Code: "last"},
			}}},
		},
		AffectedServices: make([]domain.AffectedService, 9),
	}
	for i := 4; i < 9; i++ {
		r.AffectedServices[i].Blocking = true
	}
	r.AffectedServices[8].ServiceID = "billing"
	r.AffectedServices[8].Requirements = []domain.ReviewRequirement{{ReleaseCondition: domain.ReleaseCondition{Trigger: domain.SignedInterface}}, {ReleaseCondition: domain.ReleaseCondition{Trigger: domain.SignedOperation}}}
	r.AffectedServices[8].AffectedOperations = []string{"getOrder"}
	b := r.Brief()
	if b.Token != r.CheckToken || b.Safe || !b.Proposal || b.ChangeType != domain.ChangeMajor || len(b.Interfaces) != 2 ||
		b.Breaking != 3 || b.MoreFindings != 2 || len(b.Findings) != 5 || b.Findings[0].Code != "first" || b.Findings[2].Code != "last" ||
		b.Findings[3].Severity != "unknown" || b.Findings[4].Severity != domain.SeverityWarning || b.Findings[0].Interface != "events" {
		t.Fatal(b)
	}
	if b.Signed != 2 || b.Blocking != 5 || b.MoreConsumers != 4 || len(b.Consumers) != 5 || b.Consumers[0].ID != "billing" ||
		b.Consumers[0].Signed != 2 || b.Consumers[0].FirstOperation != "getOrder" || !b.Consumers[4].Blocking {
		t.Fatal(b)
	}
	if len(b.Evidence.Rows) != 5 || b.Evidence.OmittedRows != 6 || len(r.Evidence.Rows) != 8 || r.Evidence.OmittedRows != 3 || r.AffectedServices[0].Blocking {
		t.Fatal("truncation mutated full report or lost evidence counts")
	}
	raw, err := json.Marshal(b)
	if err != nil || strings.Contains(string(raw), "private") {
		t.Fatal(err, string(raw))
	}
}
