package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

type releaseCallerPage[T any] struct {
	coordinator.DeploymentCallers
	Total       int            `json:"total"`
	Offset      int            `json:"offset"`
	Items       []T            `json:"items"`
	Next        map[string]any `json:"next_arguments,omitempty"`
	MaxTraceAge string         `json:"max_breaking_trace_age,omitempty"`
	Guidance    string         `json:"guidance"`
}

func (s *Server) releaseCallers(ctx context.Context, traceAge time.Duration, section, contract, digest, expected string, from coordinator.DeploymentBaselines, limit, offset int) (any, error) {
	if offset != 0 && (digest == "" || expected == "") {
		return nil, domain.InvalidInput("Use next_arguments from the caller comparison.")
	}
	report, err := s.coordinator.DeploymentCallers(ctx, contract, from)
	if err != nil {
		return nil, err
	}
	if digest != "" && digest != report.Publication.SHA256 {
		return nil, domain.Conflict("RECEIPT_MISMATCH", "Check the publication checksum and server.")
	}
	report.Summary.Example = nil
	if section == "missing_callers" || section == "missing_traces" {
		coverage := report.Summary.BreakingCoverage
		if coverage == nil {
			return nil, domain.Conflict("BREAKING_COVERAGE_UNAVAILABLE", "The server could not assess breaking operations. Check section=current for holds.")
		}
		coverage.Example = nil
		coverage.TraceExample = nil
		if section == "missing_traces" {
			gaps := coverage.MissingTraces(time.Now(), traceAge)
			return linkPage(section, report, gaps, from, expected, limit, offset, traceAge, "Check trace propagation and the requested time window. A link cannot establish current deployment, field usage or consent.")
		}
		return linkPage(section, report, coverage.Gaps, from, expected, limit, offset, 0, "Breaking operations without a specific active caller and findings whose scope is unknown. Check external clients before deployment.")
	}
	if section == "agreements" {
		return linkPage(section, report, report.Summary.Agreements.Links, from, expected, limit, offset, 0, "Active specific links on changed operations. Check unmatched traffic separately. Conditions identify required reviews. Check the live gate for consent.")
	}
	return linkPage(section, report, report.Summary.Changes, from, expected, limit, offset, 0, "Caller comparison only. Check approvals separately and rerun release gate --freeze-callers at deployment.")
}

func linkPage[T any](section string, report *coordinator.DeploymentCallers, items []T, from coordinator.DeploymentBaselines, expected string, limit, offset int, age time.Duration, guidance string) (*releaseCallerPage[T], error) {
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(struct {
		Age     time.Duration
		Section string
		Report  *coordinator.DeploymentCallers
		Items   []T
		From    coordinator.DeploymentBaselines
	}{age, section, report, items, from}); err != nil {
		return nil, err
	}
	token := fmt.Sprintf("%x", hash.Sum(nil))
	if expected != "" && expected != token {
		return nil, domain.Conflict("CALLER_COMPARISON_CHANGED", "Caller evidence or the review changed. Restart at the first page.")
	}
	total := len(items)
	start := min(total, offset)
	end := start + min(total-start, limit)
	page := &releaseCallerPage[T]{DeploymentCallers: *report, Total: total, Offset: offset, Items: append([]T{}, items[start:end]...), Guidance: guidance}
	if end < total {
		page.Next = releaseNext(section, report.ContractID, report.Publication.SHA256, token, from, limit, end)
	}
	if age > 0 {
		page.MaxTraceAge = age.String()
		if page.Next != nil {
			page.Next["max_breaking_trace_age"] = page.MaxTraceAge
		}
	}
	return page, nil
}
