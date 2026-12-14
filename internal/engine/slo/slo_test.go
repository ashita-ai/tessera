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

func TestGuaranteeBlockTransitions(t *testing.T) {
	days := 30
	oldG := &domain.ServiceGuarantees{AuthScheme: "bearer", DeprecationDays: &days}
	newG := &domain.ServiceGuarantees{AuthScheme: "bearer"}
	for _, tc := range []struct {
		old, next *domain.ServiceGuarantees
		code      string
	}{
		{nil, oldG, "SLO_AUTH_SCHEME_CHANGED"},
		{oldG, newG, "SLO_DEPRECATION_WINDOW_REMOVED"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			var found bool
			for _, change := range slo.Diff(tc.old, tc.next, domain.CompatBackward) {
				if change.Code == tc.code && change.Severity == domain.SeverityBreaking {
					found = true
				}
			}
			if !found {
				t.Fatalf("missed %s", tc.code)
			}
			for _, change := range slo.Diff(tc.old, tc.next, domain.CompatNone) {
				if change.Severity == domain.SeverityBreaking {
					t.Fatalf("disabled mode blocked: %+v", change)
				}
			}
		})
	}
}

func TestCompatibleGuaranteeEdits(t *testing.T) {
	threshold := 210.0
	before := &domain.ServiceGuarantees{AuthScheme: "bearer", CustomGuarantees: map[string]any{"retention": 30}}
	after := &domain.ServiceGuarantees{AuthScheme: "bearer", CustomGuarantees: map[string]any{"retention": 30.0}}
	if changes := slo.Diff(before, after, domain.CompatBackward); len(changes) > 0 {
		t.Fatalf("numeric round-trip made a false change: %+v", changes)
	}
	after.LatencyP99Ms = &threshold
	if changes := slo.Diff(before, after, domain.CompatBackward); len(changes) != 1 || changes[0].Severity != domain.SeverityInfo {
		t.Fatalf("new guarantee missing: %+v", changes)
	}
}
