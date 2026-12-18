package coordinator

import (
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestCallerAgreements(t *testing.T) {
	row := EvidenceRow{Source: "declared", ConsumerID: "billing", InterfaceID: "public", Operation: "GET /items", Match: "exact", Status: domain.DepActive, DependencyID: "rule", ConditionID: "review"}
	transfer := row
	transfer.Source = "static"
	transfer.DeclarationID = "rule"
	transfer.DependencyID = "match"
	obs := row
	obs.Source = "otlp"
	obs.LinkedServerSpans = 1
	obs.ObservedCalls = 1
	other := transfer
	other.InterfaceID = "admin"
	hint := transfer
	hint.Match = "ambiguous_route"
	hint.ConsumerID = "unknown"
	noRule := row
	noRule.ConditionID = ""
	noRule.ConsumerID = "mobile"
	noRule.DependencyID = "noRule"
	rejected := noRule
	rejected.Status = domain.DepRejected
	rejected.ConsumerID = "retired"
	old := ReleaseEvidence{Rows: []EvidenceRow{row}}
	now := ReleaseEvidence{Rows: []EvidenceRow{row, transfer, transfer, obs, other, noRule, hint, rejected}}
	result := compareCallers(old, now)
	a := result.Agreements
	if result.CurrentLinks != 3 || len(a.Links) != 3 || a.Declared != 2 || a.Conditioned != 1 {
		t.Fatal(a)
	}
	if first := a.Links[0]; first.InterfaceID != "admin" || first.DeclarationID != "" || first.ConditionID != "" || !first.New || first.TraceLinked {
		t.Fatal(first)
	}
	if second := a.Links[1]; second.DeclarationID != "noRule" || second.ConsumerID != "mobile" || second.ConditionID != "" {
		t.Fatal(second)
	}
	if last := a.Links[2]; last.DeclarationID != "rule" || last.ConditionID != "review" || last.New || !last.TraceLinked || !slices.Equal(last.Sources, []string{"declared", "static", "otlp"}) {
		t.Fatal(last)
	}
}
