package mcp

import (
	"context"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

type rolloutConsumer struct {
	ID         string             `json:"consumer_id"`
	Name       string             `json:"consumer"`
	Owner      string             `json:"owner_team_id"`
	Signed     int                `json:"signed_conditions"`
	Conditions int                `json:"conditions"`
	Response   domain.AckResponse `json:"response,omitempty"`
	Previous   string             `json:"previous_response_id"`
}

type rolloutPage struct {
	CheckedAgreements int                        `json:"checked_agreements,omitempty"`
	CallerChanges     *coordinator.CallerChanges `json:"caller_changes,omitempty"`
	Publication       coordinator.ReceiptRef     `json:"publication"`
	Proposal          coordinator.ReceiptRef     `json:"proposal"`
	ReviewSHA256      string                     `json:"review_sha256"`
	ContractID        string                     `json:"contract_id"`
	ScopeCurrent      bool                       `json:"scope_current"`
	Outstanding       int                        `json:"outstanding"`
	Required          int                        `json:"required"`
	Offset            int                        `json:"offset"`
	Items             []rolloutConsumer          `json:"items"`
	Next              map[string]any             `json:"next_arguments,omitempty"`
	Guidance          string                     `json:"guidance"`
}

// Returning the original publication's obligations here would attribute
// consent to the wrong deployment. Require the deployer's pins again.
func (s *Server) rollout(ctx context.Context, contract, digest, expected string, deployed coordinator.DeploymentBaselines, pins standingPins, limit, offset int) (*rolloutPage, error) {
	if !deployed.Specified() {
		return nil, domain.InvalidInput("Supply the actual deployment pins used for section=transition.")
	}
	if offset != 0 && (expected == "" || digest == "") {
		return nil, domain.InvalidInput("Use next_arguments from the rollout review.")
	}
	status, err := s.coordinator.CurrentRollout(ctx, contract, pins.ids()...)
	if err != nil {
		return nil, err
	}
	proposal := status.Review.Proposal
	d := proposal.Document
	if err := d.CheckBaselines(deployed); err != nil {
		return nil, domain.Conflict("ROLLOUT_BASELINE_MISMATCH", err.Error())
	}
	publication := d.Rollout.Publication
	if digest != "" && digest != publication.SHA256 {
		return nil, domain.Conflict("RECEIPT_MISMATCH", "Check the publication checksum and server.")
	}
	token := status.SHA256
	if !status.ScopeCurrent {
		token = "stale-" + token
	}
	if err := pins.check(d.ServiceID, status.AgreementDigests); err != nil {
		return nil, err
	}
	cursor := pins.rolloutCursor(token)
	if offset > 0 {
		token = cursor
	}
	if expected != "" && expected != token {
		return nil, domain.Conflict("ROLLOUT_CHANGED", "The rollout changed. Restart from the first page.")
	}
	page := &rolloutPage{Publication: publication, Proposal: proposal.ReceiptRef, ReviewSHA256: status.SHA256, ContractID: contract, ScopeCurrent: status.ScopeCurrent, Outstanding: len(status.Outstanding), Offset: offset, Items: []rolloutConsumer{}}
	page.CheckedAgreements = len(pins)
	if offset == 0 {
		page.CallerChanges = status.CallerChanges
	}
	decided := map[string]coordinator.RolloutDecision{}
	for _, decision := range status.Review.Decisions {
		decided[decision.ConsumerID] = decision
	}
	for _, o := range d.Obligations {
		if !o.Blocking {
			continue
		}
		page.Required++
		if page.Required <= offset || len(page.Items) >= limit {
			continue
		}
		row := rolloutConsumer{ID: o.ConsumerID, Name: o.Consumer, Owner: o.OwnerTeamID, Conditions: len(o.Requirements), Previous: "none"}
		for _, req := range o.Requirements {
			if req.Trigger.Signed() {
				row.Signed++
			}
		}
		if v, ok := decided[o.ConsumerID]; ok {
			row.Previous, row.Response = v.ID, v.Response
		}
		page.Items = append(page.Items, row)
	}
	if offset < page.Required-len(page.Items) {
		page.Next = releaseNext("rollout", contract, publication.SHA256, cursor, deployed, limit, offset+len(page.Items))
		if len(pins) > 0 {
			page.Next["require_agreements"] = pins.pairs()
		}
	}
	switch {
	case !status.ScopeCurrent:
		page.Guidance = "Hold deployment. The scope changed. Repeat section=transition before requesting fresh consent."
	case page.Outstanding > 0:
		page.Guidance = "Hold deployment. Inspect the rollout proposal and resolve outstanding consumer decisions. Only the consumer team can approve."
	default:
		page.Guidance = "Check the exact deployment with release gate --rollout-sha256 and independently retained review and publication digests."
	}
	return page, nil
}
