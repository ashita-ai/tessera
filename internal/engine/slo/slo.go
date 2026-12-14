package slo

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Diff compares two ServiceGuarantees specifications and returns operational/behavioral
// breaking changes (relaxed latency SLO, lowered availability, tighter rate limits,
// changed auth scheme, removed idempotency, shortened deprecation window).
func Diff(oldG, newG *domain.ServiceGuarantees, mode domain.CompatibilityMode) []domain.DiffChange {
	if oldG == nil && newG == nil {
		return nil
	}
	var changes []domain.DiffChange

	// New guarantees can also introduce caller requirements such as authentication.
	if oldG == nil && newG != nil {
		changes = append(changes, domain.DiffChange{
			Code:      "SLO_ADDED",
			Path:      "guarantees",
			Direction: "slo",
			Severity:  domain.SeverityInfo,
			Message:   "Service operational guarantees added",
		})
		oldG = &domain.ServiceGuarantees{}
	}

	// Removing all guarantees weakens consumer expectations.
	if oldG != nil && newG == nil {
		sev := domain.SeverityBreaking
		if mode == domain.CompatNone {
			sev = domain.SeverityInfo
		}
		changes = append(changes, domain.DiffChange{
			Code:      "SLO_REMOVED",
			Path:      "guarantees",
			Direction: "slo",
			Severity:  sev,
			Message:   "All operational guarantees were removed from the contract",
		})
		return changes
	}

	// Latency P99: increasing budget (slower allowed latency) is breaking for consumers with tight timeouts.
	diffMaxThreshold(&changes, "guarantees.latency_p99_ms", "p99 latency budget", "ms", oldG.LatencyP99Ms, newG.LatencyP99Ms, mode)
	diffMaxThreshold(&changes, "guarantees.latency_p95_ms", "p95 latency budget", "ms", oldG.LatencyP95Ms, newG.LatencyP95Ms, mode)
	diffMaxThreshold(&changes, "guarantees.max_error_rate_pct", "max error rate", "%", oldG.MaxErrorRatePct, newG.MaxErrorRatePct, mode)

	// Availability: lowering availability percentage is breaking.
	if oldG.AvailabilityPct != nil {
		if newG.AvailabilityPct == nil {
			changes = append(changes, domain.DiffChange{
				Code:      "SLO_AVAILABILITY_REMOVED",
				Path:      "guarantees.availability_pct",
				Direction: "slo",
				Severity:  sevForMode(mode),
				OldValue:  fmt.Sprintf("%g%%", *oldG.AvailabilityPct),
				Message:   fmt.Sprintf("Availability SLO (%g%%) was removed", *oldG.AvailabilityPct),
			})
		} else if *newG.AvailabilityPct < *oldG.AvailabilityPct {
			changes = append(changes, domain.DiffChange{
				Code:      "SLO_AVAILABILITY_RELAXED",
				Path:      "guarantees.availability_pct",
				Direction: "slo",
				Severity:  sevForMode(mode),
				OldValue:  fmt.Sprintf("%g%%", *oldG.AvailabilityPct),
				NewValue:  fmt.Sprintf("%g%%", *newG.AvailabilityPct),
				Message:   fmt.Sprintf("Availability SLO lowered from %g%% to %g%%", *oldG.AvailabilityPct, *newG.AvailabilityPct),
			})
		} else if *newG.AvailabilityPct > *oldG.AvailabilityPct {
			changes = append(changes, domain.DiffChange{
				Code:      "SLO_AVAILABILITY_IMPROVED",
				Path:      "guarantees.availability_pct",
				Direction: "slo",
				Severity:  domain.SeverityInfo,
				OldValue:  fmt.Sprintf("%g%%", *oldG.AvailabilityPct),
				NewValue:  fmt.Sprintf("%g%%", *newG.AvailabilityPct),
				Message:   fmt.Sprintf("Availability SLO improved from %g%% to %g%%", *oldG.AvailabilityPct, *newG.AvailabilityPct),
			})
		}
	}

	// Rate limit RPS: lowering allowed RPS breaks consumers operating near the previous quota.
	if oldG.RateLimitRPS != nil {
		if newG.RateLimitRPS != nil && *newG.RateLimitRPS < *oldG.RateLimitRPS {
			changes = append(changes, domain.DiffChange{
				Code:      "SLO_RATE_LIMIT_TIGHTENED",
				Path:      "guarantees.rate_limit_rps",
				Direction: "slo",
				Severity:  sevForMode(mode),
				OldValue:  fmt.Sprintf("%d", *oldG.RateLimitRPS),
				NewValue:  fmt.Sprintf("%d", *newG.RateLimitRPS),
				Message:   fmt.Sprintf("Rate limit tightened from %d RPS to %d RPS", *oldG.RateLimitRPS, *newG.RateLimitRPS),
			})
		} else if newG.RateLimitRPS != nil && *newG.RateLimitRPS > *oldG.RateLimitRPS {
			changes = append(changes, domain.DiffChange{
				Code:      "SLO_RATE_LIMIT_INCREASED",
				Path:      "guarantees.rate_limit_rps",
				Direction: "slo",
				Severity:  domain.SeverityInfo,
				OldValue:  fmt.Sprintf("%d", *oldG.RateLimitRPS),
				NewValue:  fmt.Sprintf("%d", *newG.RateLimitRPS),
				Message:   fmt.Sprintf("Rate limit increased from %d RPS to %d RPS", *oldG.RateLimitRPS, *newG.RateLimitRPS),
			})
		}
	} else if newG.RateLimitRPS != nil {
		changes = append(changes, domain.DiffChange{
			Code:      "SLO_RATE_LIMIT_ADDED",
			Path:      "guarantees.rate_limit_rps",
			Direction: "slo",
			Severity:  domain.SeverityWarning,
			NewValue:  fmt.Sprintf("%d", *newG.RateLimitRPS),
			Message:   fmt.Sprintf("New rate limit introduced: %d RPS", *newG.RateLimitRPS),
		})
	}

	// Auth scheme change breaks callers.
	if oldG.AuthScheme != newG.AuthScheme {
		sev := sevForMode(mode)
		if newG.AuthScheme == "" || newG.AuthScheme == "none" {
			sev = domain.SeverityWarning
		}
		changes = append(changes, domain.DiffChange{
			Code:      "SLO_AUTH_SCHEME_CHANGED",
			Path:      "guarantees.auth_scheme",
			Direction: "auth",
			Severity:  sev,
			OldValue:  oldG.AuthScheme,
			NewValue:  newG.AuthScheme,
			Message:   fmt.Sprintf("Auth scheme changed from %q to %q", oldG.AuthScheme, newG.AuthScheme),
		})
	}

	// Idempotency guarantee removed (true -> false or nil) breaks retry-safe consumers.
	if oldG.Idempotent != nil && *oldG.Idempotent {
		if newG.Idempotent == nil || !*newG.Idempotent {
			changes = append(changes, domain.DiffChange{
				Code:      "SLO_IDEMPOTENCY_REMOVED",
				Path:      "guarantees.idempotent",
				Direction: "slo",
				Severity:  sevForMode(mode),
				OldValue:  "true",
				NewValue:  "false",
				Message:   "Idempotency guarantee was removed",
			})
		}
	}

	// Losing the notice period entirely is at least as disruptive as shortening it.
	if oldG.DeprecationDays != nil && newG.DeprecationDays == nil {
		changes = append(changes, domain.DiffChange{
			Code: "SLO_DEPRECATION_WINDOW_REMOVED", Path: "guarantees.deprecation_days", Direction: "slo",
			Severity: sevForMode(mode), OldValue: fmt.Sprintf("%d", *oldG.DeprecationDays),
			Message: fmt.Sprintf("The %d-day deprecation notice period was removed", *oldG.DeprecationDays),
		})
	} else if oldG.DeprecationDays != nil && *newG.DeprecationDays < *oldG.DeprecationDays {
		changes = append(changes, domain.DiffChange{
			Code:      "SLO_DEPRECATION_WINDOW_SHORTENED",
			Path:      "guarantees.deprecation_days",
			Direction: "slo",
			Severity:  sevForMode(mode),
			OldValue:  fmt.Sprintf("%d", *oldG.DeprecationDays),
			NewValue:  fmt.Sprintf("%d", *newG.DeprecationDays),
			Message:   fmt.Sprintf("Deprecation window shortened from %d days to %d days", *oldG.DeprecationDays, *newG.DeprecationDays),
		})
	}

	// Compatible edits, including adding an SLO to an existing block,
	// must not disappear as no-ops. Compare the persisted JSON form so a
	// numeric custom value decoded as float64 still matches its original.
	if len(changes) == 0 {
		before, errBefore := json.Marshal(oldG)
		after, errAfter := json.Marshal(newG)
		if errBefore != nil || errAfter != nil || !bytes.Equal(before, after) {
			changes = append(changes, domain.DiffChange{
				Code: "SLO_UPDATED", Path: "guarantees", Direction: "slo", Severity: domain.SeverityInfo,
				Message: "Operational guarantees changed without a detected regression",
			})
		}
	}
	return changes
}

func diffMaxThreshold(changes *[]domain.DiffChange, path, label, unit string, oldVal, newVal *float64, mode domain.CompatibilityMode) {
	if oldVal == nil {
		return
	}
	if newVal == nil {
		*changes = append(*changes, domain.DiffChange{
			Code:      "SLO_THRESHOLD_REMOVED",
			Path:      path,
			Direction: "slo",
			Severity:  sevForMode(mode),
			OldValue:  fmt.Sprintf("%g%s", *oldVal, unit),
			Message:   fmt.Sprintf("%s (%g%s) was removed", label, *oldVal, unit),
		})
		return
	}
	if *newVal > *oldVal {
		*changes = append(*changes, domain.DiffChange{
			Code:      "SLO_THRESHOLD_RELAXED",
			Path:      path,
			Direction: "slo",
			Severity:  sevForMode(mode),
			OldValue:  fmt.Sprintf("%g%s", *oldVal, unit),
			NewValue:  fmt.Sprintf("%g%s", *newVal, unit),
			Message:   fmt.Sprintf("%s relaxed from %g%s to %g%s", label, *oldVal, unit, *newVal, unit),
		})
	} else if *newVal < *oldVal {
		*changes = append(*changes, domain.DiffChange{
			Code:      "SLO_THRESHOLD_IMPROVED",
			Path:      path,
			Direction: "slo",
			Severity:  domain.SeverityInfo,
			OldValue:  fmt.Sprintf("%g%s", *oldVal, unit),
			NewValue:  fmt.Sprintf("%g%s", *newVal, unit),
			Message:   fmt.Sprintf("%s tightened from %g%s to %g%s", label, *oldVal, unit, *newVal, unit),
		})
	}
}

func sevForMode(mode domain.CompatibilityMode) domain.ChangeSeverity {
	if mode == domain.CompatNone {
		return domain.SeverityInfo
	}
	return domain.SeverityBreaking
}
