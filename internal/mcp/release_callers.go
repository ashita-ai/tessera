package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

type releaseCallerPage struct {
	coordinator.DeploymentCallers
	Total    int                        `json:"total"`
	Offset   int                        `json:"offset"`
	Items    []coordinator.CallerChange `json:"items"`
	Next     map[string]any             `json:"next_arguments,omitempty"`
	Guidance string                     `json:"guidance"`
}

func (s *Server) releaseCallers(ctx context.Context, contract, digest, expected string, from coordinator.DeploymentBaselines, limit, offset int) (*releaseCallerPage, error) {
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
	changes := report.Summary.Changes
	report.Summary.Example = nil
	// Bind even the undisplayed links. Replacing one reader with another
	// can leave all totals and the first example unchanged.
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(struct {
		Report  *coordinator.DeploymentCallers
		Changes []coordinator.CallerChange
		From    coordinator.DeploymentBaselines
	}{report, changes, from}); err != nil {
		return nil, err
	}
	token := fmt.Sprintf("%x", hash.Sum(nil))
	if expected != "" && expected != token {
		return nil, domain.Conflict("CALLER_COMPARISON_CHANGED", "Caller evidence or the review changed. Restart at the first page.")
	}
	total := len(changes)
	start := min(total, offset)
	end := start + min(total-start, limit)
	page := &releaseCallerPage{DeploymentCallers: *report, Total: total, Offset: offset, Items: append([]coordinator.CallerChange{}, changes[start:end]...), Guidance: "Caller comparison only. Check approvals separately and rerun release gate --freeze-callers at deployment."}
	if end < total {
		page.Next = releaseNext("callers", contract, report.Publication.SHA256, token, from, limit, end)
	}
	return page, nil
}
