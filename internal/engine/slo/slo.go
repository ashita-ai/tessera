package slo

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Diff reports each change to operational guarantees, including compatible
// edits made in the same submission as a regression.
func Diff(oldG, newG *domain.ServiceGuarantees, mode domain.CompatibilityMode) []domain.DiffChange {
	if oldG == nil && newG == nil {
		return nil
	}
	var changes []domain.DiffChange

	// New guarantees can also introduce caller requirements such as authentication.
	if oldG == nil {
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
	if newG == nil {
		changes = append(changes, domain.DiffChange{
			Code:      "SLO_REMOVED",
			Path:      "guarantees",
			Direction: "slo",
			Severity:  sevForMode(mode),
			Message:   "All operational guarantees were removed from the contract",
		})
		return diffCustom(changes, oldG.CustomGuarantees, nil)
	}

	// Latency P99: increasing budget (slower allowed latency) is breaking for consumers with tight timeouts.
	changes = diffMaxThreshold(changes, "guarantees.latency_p99_ms", "p99 latency budget", "ms", oldG.LatencyP99Ms, newG.LatencyP99Ms, mode)
	changes = diffMaxThreshold(changes, "guarantees.latency_p95_ms", "p95 latency budget", "ms", oldG.LatencyP95Ms, newG.LatencyP95Ms, mode)
	changes = diffMaxThreshold(changes, "guarantees.max_error_rate_pct", "max error rate", "%", oldG.MaxErrorRatePct, newG.MaxErrorRatePct, mode)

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
	} else if newG.AvailabilityPct != nil {
		changes = append(changes, domain.DiffChange{
			Code: "SLO_AVAILABILITY_ADDED", Path: "guarantees.availability_pct", Direction: "slo",
			Severity: domain.SeverityInfo, NewValue: fmt.Sprintf("%g%%", *newG.AvailabilityPct),
			Message: fmt.Sprintf("Added an availability target of %g%%", *newG.AvailabilityPct),
		})
	}

	// Rate limit RPS: lowering allowed RPS breaks consumers operating near the previous quota.
	if oldG.RateLimitRPS != nil {
		if newG.RateLimitRPS == nil {
			changes = append(changes, domain.DiffChange{
				Code: "SLO_RATE_LIMIT_REMOVED", Path: "guarantees.rate_limit_rps", Direction: "slo",
				Severity: domain.SeverityInfo, OldValue: fmt.Sprint(*oldG.RateLimitRPS),
				Message: fmt.Sprintf("Removed the declared rate limit of %d RPS", *oldG.RateLimitRPS),
			})
		} else if *newG.RateLimitRPS < *oldG.RateLimitRPS {
			changes = append(changes, domain.DiffChange{
				Code:      "SLO_RATE_LIMIT_TIGHTENED",
				Path:      "guarantees.rate_limit_rps",
				Direction: "slo",
				Severity:  sevForMode(mode),
				OldValue:  fmt.Sprintf("%d", *oldG.RateLimitRPS),
				NewValue:  fmt.Sprintf("%d", *newG.RateLimitRPS),
				Message:   fmt.Sprintf("Rate limit tightened from %d RPS to %d RPS", *oldG.RateLimitRPS, *newG.RateLimitRPS),
			})
		} else if *newG.RateLimitRPS > *oldG.RateLimitRPS {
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

	changes = diffIdempotency(changes, oldG.Idempotent, newG.Idempotent, mode)

	// Losing the notice period entirely is at least as disruptive as shortening it.
	switch {
	case oldG.DeprecationDays == nil && newG.DeprecationDays != nil:
		changes = append(changes, domain.DiffChange{
			Code: "SLO_DEPRECATION_WINDOW_ADDED", Path: "guarantees.deprecation_days", Direction: "slo",
			Severity: domain.SeverityInfo, NewValue: fmt.Sprint(*newG.DeprecationDays),
			Message: fmt.Sprintf("Added a %d-day deprecation notice period", *newG.DeprecationDays),
		})
	case oldG.DeprecationDays != nil && newG.DeprecationDays == nil:
		changes = append(changes, domain.DiffChange{
			Code: "SLO_DEPRECATION_WINDOW_REMOVED", Path: "guarantees.deprecation_days", Direction: "slo",
			Severity: sevForMode(mode), OldValue: fmt.Sprintf("%d", *oldG.DeprecationDays),
			Message: fmt.Sprintf("The %d-day deprecation notice period was removed", *oldG.DeprecationDays),
		})
	case oldG.DeprecationDays != nil && *newG.DeprecationDays < *oldG.DeprecationDays:
		changes = append(changes, domain.DiffChange{
			Code:      "SLO_DEPRECATION_WINDOW_SHORTENED",
			Path:      "guarantees.deprecation_days",
			Direction: "slo",
			Severity:  sevForMode(mode),
			OldValue:  fmt.Sprintf("%d", *oldG.DeprecationDays),
			NewValue:  fmt.Sprintf("%d", *newG.DeprecationDays),
			Message:   fmt.Sprintf("Deprecation window shortened from %d days to %d days", *oldG.DeprecationDays, *newG.DeprecationDays),
		})
	case oldG.DeprecationDays != nil && *newG.DeprecationDays > *oldG.DeprecationDays:
		changes = append(changes, domain.DiffChange{
			Code: "SLO_DEPRECATION_WINDOW_EXTENDED", Path: "guarantees.deprecation_days", Direction: "slo",
			Severity: domain.SeverityInfo, OldValue: fmt.Sprint(*oldG.DeprecationDays), NewValue: fmt.Sprint(*newG.DeprecationDays),
			Message: fmt.Sprintf("Deprecation window extended from %d days to %d days", *oldG.DeprecationDays, *newG.DeprecationDays),
		})
	}
	return diffCustom(changes, oldG.CustomGuarantees, newG.CustomGuarantees)
}

func diffIdempotency(changes []domain.DiffChange, before, after *bool, mode domain.CompatibilityMode) []domain.DiffChange {
	if before == after || (before != nil && after != nil && *before == *after) {
		return changes
	}
	ch := domain.DiffChange{Path: "guarantees.idempotent", Direction: "slo", Severity: domain.SeverityInfo}
	if before != nil {
		ch.OldValue = fmt.Sprint(*before)
	}
	if after != nil {
		ch.NewValue = fmt.Sprint(*after)
	}
	switch {
	case before != nil && *before:
		ch.Code, ch.Message = "SLO_IDEMPOTENCY_REMOVED", "Idempotency guarantee was removed"
		ch.Severity = sevForMode(mode)
		// Keep the effective guarantee in the breaking finding so existing
		// reviews still match whether the flag was omitted or set to false.
		ch.NewValue = "false"
	case after != nil && *after:
		ch.Code, ch.Message = "SLO_IDEMPOTENCY_ADDED", "An idempotency guarantee was added"
	case after == nil:
		ch.Code, ch.Message = "SLO_IDEMPOTENCY_CHANGED", "Idempotency is no longer explicitly set to false"
	default:
		ch.Code, ch.Message = "SLO_IDEMPOTENCY_CHANGED", "Idempotency is now explicitly set to false"
	}
	return append(changes, ch)
}

// Compare the persisted JSON representation, including nested values whose
// Go numeric types can change after a round trip. Keep custom data out of
// diagnostics, which are also sent to downstream reviewers.
func diffCustom(changes []domain.DiffChange, old, next map[string]any) []domain.DiffChange {
	var added, updated, removed int
	for key, value := range old {
		replacement, ok := next[key]
		if !ok {
			removed++
			continue
		}
		before, errBefore := json.Marshal(value)
		after, errAfter := json.Marshal(replacement)
		if errBefore != nil || errAfter != nil || !bytes.Equal(before, after) {
			updated++
		}
	}
	for key := range next {
		if _, ok := old[key]; !ok {
			added++
		}
	}
	if added+updated+removed > 0 {
		changes = append(changes, domain.DiffChange{
			Code: "SLO_CUSTOM_CHANGED", Path: "guarantees.custom", Direction: "slo", Severity: domain.SeverityInfo,
			Message: fmt.Sprintf("Custom guarantees changed (%d added, %d updated, %d removed). Compare the contract values before publishing.", added, updated, removed),
		})
	}
	return changes
}

func diffMaxThreshold(changes []domain.DiffChange, path, label, unit string, oldVal, newVal *float64, mode domain.CompatibilityMode) []domain.DiffChange {
	if oldVal == nil {
		if newVal != nil {
			changes = append(changes, domain.DiffChange{
				Code: "SLO_THRESHOLD_ADDED", Path: path, Direction: "slo", Severity: domain.SeverityInfo,
				NewValue: fmt.Sprintf("%g%s", *newVal, unit),
				Message:  fmt.Sprintf("Added a %s of %g%s", label, *newVal, unit),
			})
		}
		return changes
	}
	if newVal == nil {
		return append(changes, domain.DiffChange{
			Code:      "SLO_THRESHOLD_REMOVED",
			Path:      path,
			Direction: "slo",
			Severity:  sevForMode(mode),
			OldValue:  fmt.Sprintf("%g%s", *oldVal, unit),
			Message:   fmt.Sprintf("%s (%g%s) was removed", label, *oldVal, unit),
		})
	}
	if *newVal > *oldVal {
		return append(changes, domain.DiffChange{
			Code:      "SLO_THRESHOLD_RELAXED",
			Path:      path,
			Direction: "slo",
			Severity:  sevForMode(mode),
			OldValue:  fmt.Sprintf("%g%s", *oldVal, unit),
			NewValue:  fmt.Sprintf("%g%s", *newVal, unit),
			Message:   fmt.Sprintf("%s relaxed from %g%s to %g%s", label, *oldVal, unit, *newVal, unit),
		})
	}
	if *newVal < *oldVal {
		return append(changes, domain.DiffChange{
			Code:      "SLO_THRESHOLD_IMPROVED",
			Path:      path,
			Direction: "slo",
			Severity:  domain.SeverityInfo,
			OldValue:  fmt.Sprintf("%g%s", *oldVal, unit),
			NewValue:  fmt.Sprintf("%g%s", *newVal, unit),
			Message:   fmt.Sprintf("%s tightened from %g%s to %g%s", label, *oldVal, unit, *newVal, unit),
		})
	}
	return changes
}

func sevForMode(mode domain.CompatibilityMode) domain.ChangeSeverity {
	if mode == domain.CompatNone {
		return domain.SeverityInfo
	}
	return domain.SeverityBreaking
}
