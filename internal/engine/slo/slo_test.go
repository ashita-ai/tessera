package slo_test

import (
	"encoding/json"
	"strings"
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

func TestCustomChangesAlongsideLatencyImprovement(t *testing.T) {
	before := &domain.ServiceGuarantees{
		LatencyP99Ms: new(150.0),
		CustomGuarantees: map[string]any{
			"privateLimit": 123456, "privateNote": "old-secret", "removed": nil,
			"nested": map[string]any{"retention": 30, "regions": []string{"west", "east"}},
		},
	}
	after := &domain.ServiceGuarantees{
		LatencyP99Ms: new(100.0),
		CustomGuarantees: map[string]any{
			"privateLimit": 998877, "privateNote": "new-secret", "added": nil,
			"nested": map[string]any{"regions": []any{"west", "east"}, "retention": 30.0},
		},
	}
	changes := slo.Diff(before, after, domain.CompatFull)
	if len(changes) != 2 || changes[0].Code != "SLO_THRESHOLD_IMPROVED" || changes[1].Code != "SLO_CUSTOM_CHANGED" {
		t.Fatalf("expected both changes: %+v", changes)
	}
	custom := changes[1]
	if custom.Path != "guarantees.custom" || custom.Direction != "slo" || custom.Severity != domain.SeverityInfo ||
		custom.OldValue != "" || custom.NewValue != "" || !strings.Contains(custom.Message, "1 added, 2 updated, 1 removed") {
		t.Fatalf("incorrect custom summary: %+v", custom)
	}
	data, err := json.Marshal(changes)
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"privateLimit", "privateNote", "123456", "998877", "old-secret", "new-secret"} {
		if strings.Contains(string(data), hidden) {
			t.Fatalf("custom data leaked in diff: %s", data)
		}
	}
}

func TestCustomGuaranteeTransitions(t *testing.T) {
	withCustom := &domain.ServiceGuarantees{CustomGuarantees: map[string]any{"retention": 30}}
	for _, tc := range []struct {
		old, next *domain.ServiceGuarantees
		code      string
		severity  domain.ChangeSeverity
	}{
		{nil, withCustom, "SLO_ADDED", domain.SeverityInfo},
		{withCustom, nil, "SLO_REMOVED", domain.SeverityBreaking},
	} {
		changes := slo.Diff(tc.old, tc.next, domain.CompatBackward)
		if len(changes) != 2 || changes[0].Code != tc.code || changes[0].Severity != tc.severity ||
			changes[1].Code != "SLO_CUSTOM_CHANGED" || changes[1].Severity != domain.SeverityInfo {
			t.Errorf("%s: %+v", tc.code, changes)
		}
	}
	empty := &domain.ServiceGuarantees{CustomGuarantees: map[string]any{}}
	if changes := slo.Diff(&domain.ServiceGuarantees{}, empty, domain.CompatFull); len(changes) != 0 {
		t.Fatalf("empty and omitted custom blocks differ: %+v", changes)
	}
}

func TestCompatibleGuaranteesHaveIndependentDiagnostics(t *testing.T) {
	before := &domain.ServiceGuarantees{RateLimitRPS: new(40), DeprecationDays: new(30), Idempotent: new(false)}
	after := &domain.ServiceGuarantees{
		LatencyP99Ms: new(120.0), LatencyP95Ms: new(80.0), MaxErrorRatePct: new(0.0),
		AvailabilityPct: new(99.95), Idempotent: new(true), DeprecationDays: new(60),
	}
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
		want := map[string]struct{ code, old, next string }{
			"latency_p99_ms":     {"SLO_THRESHOLD_ADDED", "", "120ms"},
			"latency_p95_ms":     {"SLO_THRESHOLD_ADDED", "", "80ms"},
			"max_error_rate_pct": {"SLO_THRESHOLD_ADDED", "", "0%"},
			"availability_pct":   {"SLO_AVAILABILITY_ADDED", "", "99.95%"},
			"rate_limit_rps":     {"SLO_RATE_LIMIT_REMOVED", "40", ""},
			"idempotent":         {"SLO_IDEMPOTENCY_ADDED", "false", "true"},
			"deprecation_days":   {"SLO_DEPRECATION_WINDOW_EXTENDED", "30", "60"},
		}
		for _, ch := range slo.Diff(before, after, mode) {
			field := strings.TrimPrefix(ch.Path, "guarantees.")
			expected, ok := want[field]
			if !ok || ch.Code != expected.code || ch.Direction != "slo" || ch.Severity != domain.SeverityInfo ||
				ch.OldValue != expected.old || ch.NewValue != expected.next || ch.Message == "" {
				t.Fatalf("%s: unexpected diagnostic %+v", mode, ch)
			}
			delete(want, field)
		}
		if len(want) != 0 {
			t.Errorf("%s: missing diagnostics: %v", mode, want)
		}
	}
}

func TestIdempotencyAndNoticeDeclarations(t *testing.T) {
	empty := &domain.ServiceGuarantees{}
	explicitFalse := &domain.ServiceGuarantees{Idempotent: new(false)}
	for _, tc := range []struct {
		old, next      *domain.ServiceGuarantees
		code, from, to string
	}{
		{empty, explicitFalse, "SLO_IDEMPOTENCY_CHANGED", "", "false"},
		{explicitFalse, empty, "SLO_IDEMPOTENCY_CHANGED", "false", ""},
		{empty, &domain.ServiceGuarantees{Idempotent: new(true)}, "SLO_IDEMPOTENCY_ADDED", "", "true"},
		{empty, &domain.ServiceGuarantees{DeprecationDays: new(14)}, "SLO_DEPRECATION_WINDOW_ADDED", "", "14"},
	} {
		changes := slo.Diff(tc.old, tc.next, domain.CompatBackward)
		if len(changes) != 1 || changes[0].Code != tc.code || changes[0].Severity != domain.SeverityInfo ||
			changes[0].OldValue != tc.from || changes[0].NewValue != tc.to {
			t.Errorf("%s: %+v", tc.code, changes)
		}
	}
}
