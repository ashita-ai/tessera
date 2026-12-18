package coordinator

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestBreakingCoverageRequiresSpecificLinksForEachInterface(t *testing.T) {
	ch := &domain.DiffChange{Code: "REMOVED"}
	changes := []breakingChange{
		{"api", "api", "GET /items/{id}", ch}, {"api", "api", "GET /items/{id}", ch},
		{"admin", "admin", "GET /items/{id}", ch}, {"api", "api", "", ch},
	}
	row := EvidenceRow{ConsumerID: "agent", InterfaceID: "api", Operation: "GET /items/{id}", Match: "route_template", Status: domain.DepActive, Source: "static"}
	for _, match := range []string{"ambiguous_route", "unscoped_interface", "declared_wildcard", "unknown_operation"} {
		other := row
		other.Match = match
		other.InterfaceID = "admin"
		c := breakingCoverage(changes, ReleaseEvidence{Rows: []EvidenceRow{row, row, other}})
		if c.Operations != 2 || c.WithoutCaller != 1 || c.Unscoped != 1 || len(c.Gaps) != 2 || c.Example.InterfaceID != "admin" || c.Gaps[1].Operation != "" || c.Gap() == "" {
			t.Fatalf("%s %+v", match, c)
		}
	}
	row.Status = domain.DepStale
	if c := breakingCoverage(changes, ReleaseEvidence{Rows: []EvidenceRow{row}}); c.WithoutCaller != 2 {
		t.Fatal(c)
	}
	old := CheckResult{SafeToShip: true, Changes: []domain.InterfaceChange{{Diff: domain.DiffResult{IsBreaking: true}}}}
	old.RequireBreakingCallers()
	if old.SafeToShip || !strings.Contains(old.Summary, "Upgrade") {
		t.Fatal(old)
	}
}
