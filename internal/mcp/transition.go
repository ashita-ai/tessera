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

type transitionPage struct {
	coordinator.Transition
	InterfacesTotal int            `json:"total_interfaces"`
	FindingsTotal   int            `json:"total_findings"`
	ConsumersTotal  int            `json:"total_consumers"`
	EvidenceTotal   int            `json:"total_evidence_rows"`
	GapsTotal       int            `json:"total_coverage_gaps"`
	Offset          int            `json:"offset"`
	Next            map[string]any `json:"next_arguments,omitempty"`
	Guidance        string         `json:"guidance"`
}

// Page each collection independently at the same offset, so an extensive
// diff cannot push the first required consumer off the first page.
func (s *Server) transition(ctx context.Context, contract, digest, expected string, deployed coordinator.DeploymentBaselines, limit, offset int) (*transitionPage, error) {
	if offset != 0 && (expected == "" || digest == "") {
		return nil, domain.InvalidInput("use next_arguments from the transition comparison")
	}
	t, err := s.coordinator.DeploymentTransition(ctx, contract, deployed)
	if err != nil {
		return nil, err
	}
	if digest != "" && t.Receipt.SHA256 != digest {
		return nil, domain.Conflict("RECEIPT_MISMATCH", "Check the receipt checksum and server.")
	}
	p := &transitionPage{Transition: *t, InterfacesTotal: len(t.Interfaces), FindingsTotal: len(t.Findings), ConsumersTotal: len(t.Consumers), EvidenceTotal: len(t.Evidence.Rows), GapsTotal: len(t.Gaps), Offset: offset}
	p.Guidance = "Diagnostic comparison only. Check the publication with section=current and run release gate before deployment."
	if !t.BaselinesMatch {
		p.Guidance = "Hold deployment. The publication reviewed a different baseline. Obtain a review covering this direct transition. Do not substitute registry IDs for deployment records."
	}
	t.CheckedAt = time.Time{}
	b, err := json.Marshal(t)
	if err != nil {
		return nil, err
	}
	token := fmt.Sprintf("%x", sha256.Sum256(b))
	if expected != "" && token != expected {
		return nil, domain.Conflict("RELEASE_STATUS_CHANGED", "The direct comparison changed. Restart from the first page.")
	}
	p.Interfaces = transitionSlice(p.Interfaces, offset, limit)
	p.Findings = transitionSlice(p.Findings, offset, limit)
	p.Consumers = transitionSlice(p.Consumers, offset, limit)
	p.Evidence.Rows = transitionSlice(p.Evidence.Rows, offset, limit)
	p.Gaps = transitionSlice(p.Gaps, offset, limit)
	total := max(p.InterfacesTotal, p.FindingsTotal, p.ConsumersTotal, p.EvidenceTotal, p.GapsTotal)
	if offset < total && limit < total-offset {
		p.Next = releaseNext("transition", contract, t.Receipt.SHA256, token, deployed, limit, offset+limit)
	}
	return p, nil
}

func transitionSlice[T any](s []T, offset, limit int) []T {
	s = s[min(len(s), offset):]
	return s[:min(len(s), limit)]
}
