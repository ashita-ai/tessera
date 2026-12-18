package mcp

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// The header always describes the entire recorded decision, even on
// filtered pages. Never recompute it from today's declarations or counters.
type releasePage struct {
	Receipt                  coordinator.ReceiptRef  `json:"receipt"`
	Proposal                 *coordinator.ReceiptRef `json:"proposal,omitempty"`
	RecordedAt               time.Time               `json:"recorded_at"`
	ServiceID                string                  `json:"service_id"`
	Service                  string                  `json:"service"`
	Environment              string                  `json:"environment"`
	ChangeSetID              string                  `json:"changeset_id,omitempty"`
	CommitSHA                string                  `json:"commit_sha,omitempty"`
	Phase                    string                  `json:"phase"`
	Decision                 string                  `json:"decision"`
	AuthenticatedBy          *domain.Principal       `json:"authenticated_by,omitempty"`
	Required                 int                     `json:"required"`
	Unmet                    int                     `json:"unmet"`
	UnauthenticatedApprovals int                     `json:"unauthenticated_approvals,omitempty"`
	Gaps                     int                     `json:"coverage_gap_count"`
	UnknownCallers           bool                    `json:"unknown_callers"`
	Unmatched                int                     `json:"unmatched_observations,omitempty"`
	Dependencies             int                     `json:"dependencies"`
	OutsideScope             int                     `json:"outside_scope,omitempty"`
	Retired                  int                     `json:"retired,omitempty"`
	Observed                 bool                    `json:"has_observed_traffic"`
	Section                  string                  `json:"section"`
	Total                    int                     `json:"total"`
	Matched                  int                     `json:"matched"`
	Offset                   int                     `json:"offset"`
	Items                    []any                   `json:"items"`
	Next                     map[string]any          `json:"next_arguments,omitempty"`
	Guidance                 string                  `json:"guidance"`
}

func (s *Server) release(ctx context.Context, args map[string]any, limit, offset int) (*releasePage, error) {
	arg := func(k string) string { v, _ := args[k].(string); return strings.TrimSpace(v) }
	lookup := store.ReleaseLookup{ID: arg("receipt_id"), ContractID: arg("contract_id"), ChangeSetID: arg("changeset_id"), Phase: arg("phase")}
	r, err := s.coordinator.GetReceipt(ctx, lookup)
	if err != nil {
		return nil, err
	}
	if expected := arg("expected_sha256"); expected != "" && expected != r.SHA256 {
		return nil, domain.Conflict("RECEIPT_MISMATCH", "The recorded checksum differs from the expected value. Verify the receipt ID and server.")
	}
	d := r.Document
	p := &releasePage{Receipt: r.ReceiptRef, Proposal: d.Proposal, RecordedAt: d.RecordedAt, ServiceID: d.ServiceID, Service: d.Service, Environment: d.Environment, ChangeSetID: d.ChangeSetID, CommitSHA: d.CommitSHA, Phase: d.Phase, Decision: d.Decision, AuthenticatedBy: d.AuthenticatedBy,
		Gaps: len(d.CoverageGaps), UnknownCallers: d.Evidence.UnknownCallers, Unmatched: d.Evidence.UnmatchedObservations, Dependencies: d.Evidence.Dependencies, OutsideScope: d.Evidence.OutsideScope, Retired: d.Evidence.Retired, Observed: d.Evidence.HasObservedTraffic,
		Section: arg("section"), Offset: offset, Items: []any{}}
	for _, o := range d.Obligations {
		if o.Blocking {
			p.Required++
			if !o.Satisfied {
				p.Unmet++
			} else if o.AuthenticatedBy == nil {
				p.UnauthenticatedApprovals++
			}
		}
	}
	switch d.Decision {
	case "pending":
		p.Guidance = "Proposal snapshot only. Read tessera_get_changeset for current approvals, conflicts and next action."
	case "overridden":
		p.Guidance = "An override bypassed review. Inspect the audit event with this receipt ID before rollout."
	case "automatic":
		p.Guidance = "No review required under the recorded policy. Check baselines and dependency coverage."
	case "approved":
		p.Guidance = "Recorded approvals apply only to this publication. Verify the deployed contract and owner credentials."
	}
	if p.Section == "" {
		p.Section = "evidence"
	}
	consumer, operation, iface := arg("consumer_id"), arg("operation"), arg("interface_id")
	if p.Section != "evidence" && (operation != "" || iface != "") || (consumer != "" && p.Section != "evidence" && p.Section != "obligations") {
		return nil, domain.InvalidInput("operation and interface_id filter evidence only. consumer_id filters evidence or obligations")
	}
	add := func(item any, match bool) {
		p.Total++
		if !match {
			return
		}
		if p.Matched >= offset && len(p.Items) < limit {
			p.Items = append(p.Items, item)
		}
		p.Matched++
	}
	switch p.Section {
	case "evidence":
		for _, v := range d.Evidence.Rows {
			add(v, (consumer == "" || consumer == v.ConsumerID) && (operation == "" || operation == v.Operation) && (iface == "" || iface == v.InterfaceID))
		}
	case "obligations":
		for _, o := range d.Obligations {
			add(o, consumer == "" || consumer == o.ConsumerID)
		}
	case "interfaces":
		for _, i := range d.Interfaces {
			add(i, true)
		}
	case "coverage_gaps":
		for _, g := range d.CoverageGaps {
			add(g, true)
		}
	}
	if offset < p.Matched-len(p.Items) {
		next := maps.Clone(args)
		delete(next, "contract_id")
		delete(next, "changeset_id")
		delete(next, "phase")
		next["receipt_id"], next["expected_sha256"], next["offset"] = r.ID, r.SHA256, offset+len(p.Items)
		p.Next = next
	}
	return p, nil
}
