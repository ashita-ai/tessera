package slo_test

import (
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/slo"
)

func TestSLODiff(t *testing.T) {
	p99Old, p99New := 100.0, 250.0
	availOld, availNew := 99.99, 99.9
	rpsOld, rpsNew := 1000, 200
	idemTrue := true

	oldG := &domain.ServiceGuarantees{
		LatencyP99Ms:    &p99Old,
		AvailabilityPct: &availOld,
		RateLimitRPS:    &rpsOld,
		AuthScheme:      "api_key",
		Idempotent:      &idemTrue,
	}
	newG := &domain.ServiceGuarantees{
		LatencyP99Ms:    &p99New,
		AvailabilityPct: &availNew,
		RateLimitRPS:    &rpsNew,
		AuthScheme:      "mtls",
	}

	changes := slo.Diff(oldG, newG, domain.CompatBackward)
	breaking := 0
	for _, c := range changes {
		if c.Severity == domain.SeverityBreaking {
			breaking++
		}
	}
	if breaking != 5 {
		t.Fatalf("expected 5 breaking SLO regressions, got %d: %+v", breaking, changes)
	}
}
