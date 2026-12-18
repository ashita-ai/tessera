package coordinator

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/google/uuid"
)

// RolloutScope binds an independent review to the original publication.
// Its interfaces carry the deployer's starting contracts. No contract,
// ChangeSet or publication receipt is updated by a rollout.
type RolloutScope struct {
	Publication ReceiptRef     `json:"publication"`
	ScopeSHA256 string         `json:"scope_sha256"`
	Findings    []CheckFinding `json:"findings,omitempty"`
}

type RolloutRequest struct {
	PublicationSHA256 string   `json:"publication_sha256"`
	ScopeSHA256       string   `json:"scope_sha256"`
	ExpectedReview    string   `json:"expected_review"`
	From              []string `json:"from_contract_ids"`
	Initial           []string `json:"initial_interfaces,omitempty"`
}

type RolloutResponse struct {
	ProposalSHA256 string             `json:"proposal_sha256"`
	ConsumerID     string             `json:"consumer_id"`
	Previous       string             `json:"previous_response_id"`
	Response       domain.AckResponse `json:"response"`
	Attestations   []Attestation      `json:"attestations,omitempty"`
}

type RolloutDecision struct {
	RolloutResponse
	ID              string           `json:"id"`
	AuthenticatedBy domain.Principal `json:"authenticated_by"`
	RespondedAt     time.Time        `json:"responded_at"`
}

// SHA256 covers the immutable proposal and the latest decision of each
// respondent. Replacing an approval, even with another approval, changes it.
type RolloutReview struct {
	Proposal  ReleaseReceipt    `json:"proposal"`
	Decisions []RolloutDecision `json:"decisions"`
}

type RolloutStatus struct {
	AgreementDigests map[string]string `json:"agreement_sha256,omitempty"`
	CallerChanges    *CallerChanges    `json:"caller_changes,omitempty"`
	Review           RolloutReview     `json:"review"`
	SHA256           string            `json:"review_sha256"`
	CheckedAt        time.Time         `json:"checked_at"`
	ScopeCurrent     bool              `json:"scope_current"`
	Outstanding      []string          `json:"outstanding"`
}

func (r *RolloutReview) digest() (string, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	return checksum(raw), nil
}

func (r *RolloutReview) decision(consumer string) *RolloutDecision {
	for i := range r.Decisions {
		if r.Decisions[i].ConsumerID == consumer {
			return &r.Decisions[i]
		}
	}
	return nil
}

func (r *RolloutReview) obligation(consumer string) *Obligation {
	for i := range r.Proposal.Document.Obligations {
		o := &r.Proposal.Document.Obligations[i]
		if o.ConsumerID == consumer && o.Blocking {
			return o
		}
	}
	return nil
}

func (c *Coordinator) loadRollout(ctx context.Context, publication ReceiptRef, throughEvent string) (*RolloutReview, error) {
	rows, err := c.store.RolloutRecords(ctx, publication.ID, throughEvent)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	invalid := domain.Conflict("ROLLOUT_INVALID", "The rollout records could not be verified.")
	r := &RolloutReview{Decisions: []RolloutDecision{}}
	for i, row := range rows {
		raw := []byte(row.Document)
		if checksum(raw) != row.SHA256 {
			return nil, invalid
		}
		if i == 0 {
			d := &r.Proposal.Document
			if row.ConsumerID != "" || json.Unmarshal(raw, d) != nil || d.ID != row.ID || d.Phase != "rollout" || d.Version != 1 || d.Rollout == nil || d.Rollout.Publication != publication {
				return nil, invalid
			}
			r.Proposal.ReceiptRef = ReceiptRef{ID: row.ID, SHA256: row.SHA256}
			continue
		}
		var decision RolloutDecision
		if json.Unmarshal(raw, &decision) != nil || decision.ID != row.ID || decision.ConsumerID != row.ConsumerID || decision.ProposalSHA256 != r.Proposal.SHA256 || r.obligation(row.ConsumerID) == nil {
			return nil, invalid
		}
		r.Decisions = append(r.Decisions, decision)
	}
	return r, nil
}

func (c *Coordinator) appendRollout(ctx context.Context, publication ReceiptRef, id, proposal, consumer string, at time.Time, document any) error {
	raw, err := json.Marshal(document)
	if err != nil {
		return err
	}
	row := store.RolloutRecord{PublicationID: publication.ID, ID: id, ConsumerID: consumer, Document: string(raw), SHA256: checksum(raw)}
	ev := &domain.AuditEvent{ID: id, OccurredAt: at, EntityType: "rollout", EntityID: proposal, Action: "rollout.proposed", Payload: map[string]any{
		"publication_id": publication.ID, "publication_sha256": publication.SHA256, "rollout_sha256": row.SHA256,
	}}
	if decision, ok := document.(RolloutDecision); ok {
		ev.Action = "rollout.responded"
		ev.Payload["consumer_id"] = consumer
		ev.Payload["response"] = decision.Response
		ev.Payload["previous_response_id"] = decision.Previous
		ev.Payload["proposal_sha256"] = decision.ProposalSHA256
	}
	if err := c.store.AppendAuditEvent(ctx, ev); err != nil {
		return err
	}
	return c.store.AppendRollout(ctx, row)
}

func (c *Coordinator) writeRollout(ctx context.Context, contract string, write func(*Coordinator, *ReleaseReceipt, *RolloutReview, domain.Principal) error) (*RolloutStatus, error) {
	actor, ok := domain.Caller(ctx)
	if !ok || actor.TeamID == "" || actor.KeyID == "" {
		return nil, &domain.AppError{Err: domain.ErrForbidden, Code: "AUTH_REQUIRED", Message: "Rollout reviews require an authenticated team credential."}
	}
	target, err := c.store.GetContract(ctx, contract)
	if err != nil {
		return nil, err
	}
	var status *RolloutStatus
	err = c.store.WithServiceTx(ctx, target.ServiceID, func(st store.Store) error {
		tx := *c
		tx.store = st
		pub, err := tx.GetReceipt(ctx, store.ReleaseLookup{ContractID: contract})
		if err != nil {
			return err
		}
		current, err := tx.loadRollout(ctx, pub.ReceiptRef, "")
		if err != nil {
			return err
		}
		if err := write(&tx, pub, current, actor); err != nil {
			return err
		}
		status, err = tx.rolloutStatus(ctx, pub, contract)
		if err != nil {
			return err
		}
		if !status.ScopeCurrent {
			return staleRollout()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return status, nil
}

func staleRollout() error {
	return domain.Conflict("ROLLOUT_STALE", "The rollout or its requirements changed. Check the latest review and preview the deployment again.")
}

func (t *rolloutComparison) complete() bool {
	return len(t.Gaps) == 0 && !t.Evidence.UnknownCallers && t.Evidence.OmittedRows == 0 && len(t.Evidence.UnreadableBaselines) == 0
}

// ProposeRollout starts with zero approvals even when another deployment
// of these bytes has already received consent.
func (c *Coordinator) ProposeRollout(ctx context.Context, contract string, in RolloutRequest) (*RolloutStatus, error) {
	return c.writeRollout(ctx, contract, func(tx *Coordinator, pub *ReleaseReceipt, current *RolloutReview, actor domain.Principal) error {
		d := pub.Document
		if actor.TeamID != d.OwnerTeamID {
			return &domain.AppError{Err: domain.ErrForbidden, Code: "PRODUCER_OWNER_REQUIRED", Message: "Only the producer team may open a rollout review."}
		}
		if err := pub.Verify(ReleasePolicy{SHA256: in.PublicationSHA256, ContractID: contract, RequireAuthenticated: true}); err != nil {
			return domain.Conflict("PUBLICATION_INVALID", err.Error())
		}
		previous := "none"
		if current != nil {
			var err error
			previous, err = current.digest()
			if err != nil {
				return err
			}
		}
		if in.ExpectedReview != previous {
			return staleRollout()
		}
		from := DeploymentBaselines{ContractIDs: in.From, InitialInterfaces: in.Initial}
		t, err := tx.compareRollout(ctx, contract, pub, from)
		if err != nil {
			return err
		}
		if !t.complete() {
			return domain.Conflict("ROLLOUT_INCOMPLETE", "Resolve missing caller or baseline evidence before opening a rollout review.")
		}
		if t.ScopeSHA256 != in.ScopeSHA256 {
			return staleRollout()
		}
		for _, p := range t.Interfaces {
			if p.From == p.To || p.From == "" && p.ReviewedFrom != "" {
				return domain.InvalidInput("Supply the prior deployed contract for each updated interface.")
			}
		}
		for _, a := range t.affected {
			if a.Blocking && a.OwnerTeamID == "" {
				return domain.Conflict("ROLLOUT_UNOWNED", "Assign a team to every required consumer first.")
			}
		}
		doc := ReleaseDocument{Version: 1, Phase: "rollout", Decision: "pending", ID: uuid.NewString(), RecordedAt: time.Now().UTC(), AuthenticatedBy: &actor,
			Service: d.Service, ServiceID: d.ServiceID, OwnerTeamID: d.OwnerTeamID, Environment: d.Environment, CommitSHA: d.CommitSHA, Interfaces: t.interfaces,
			Obligations: obligations(t.affected, nil), Evidence: t.Evidence, Rollout: &RolloutScope{Publication: pub.ReceiptRef, ScopeSHA256: t.ScopeSHA256, Findings: t.Findings}}
		return tx.appendRollout(ctx, pub.ReceiptRef, doc.ID, doc.ID, "", doc.RecordedAt, doc)
	})
}

func (c *Coordinator) RespondRollout(ctx context.Context, contract string, in RolloutResponse) (*RolloutStatus, error) {
	if in.ConsumerID == "" || in.Previous == "" || in.Response != domain.AckApproved && in.Response != domain.AckBlocked {
		return nil, domain.InvalidInput("Provide consumer_id, previous_response_id (none for the first response), and approved or blocked.")
	}
	return c.writeRollout(ctx, contract, func(tx *Coordinator, pub *ReleaseReceipt, r *RolloutReview, actor domain.Principal) error {
		if r == nil || r.Proposal.SHA256 != in.ProposalSHA256 {
			return staleRollout()
		}
		o := r.obligation(in.ConsumerID)
		if o == nil {
			return domain.InvalidInput("Choose a required consumer for this rollout.")
		}
		svc, err := tx.store.GetService(ctx, in.ConsumerID)
		if err != nil {
			return err
		}
		if err := domain.RequireOwner(ctx, svc.OwnerTeamID); err != nil {
			return err
		}
		previous := "none"
		if last := r.decision(in.ConsumerID); last != nil {
			previous = last.ID
		}
		if o.OwnerTeamID != actor.TeamID || in.Previous != previous {
			return staleRollout()
		}
		if in.Response == domain.AckApproved {
			if err := verifyChecks(r.Proposal.Document, *o, previous, r.Proposal.SHA256, in.Attestations); err != nil {
				return err
			}
		} else if len(in.Attestations) > 0 {
			return domain.InvalidInput("Only approvals accept signed checks.")
		}
		decision := RolloutDecision{RolloutResponse: in, ID: uuid.NewString(), AuthenticatedBy: actor, RespondedAt: time.Now().UTC()}
		return tx.appendRollout(ctx, pub.ReceiptRef, decision.ID, r.Proposal.ID, in.ConsumerID, decision.RespondedAt, decision)
	})
}

func (c *Coordinator) CurrentRollout(ctx context.Context, contract string, agreementIDs ...string) (*RolloutStatus, error) {
	return readSnapshot(ctx, c, func(tx *Coordinator) (*RolloutStatus, error) {
		pub, err := tx.GetReceipt(ctx, store.ReleaseLookup{ContractID: contract})
		if err != nil {
			return nil, err
		}
		status, err := tx.rolloutStatus(ctx, pub, contract)
		if err != nil {
			return nil, err
		}
		status.AgreementDigests, err = tx.agreementDigests(ctx, pub.Document.ServiceID, agreementIDs)
		if err != nil {
			return nil, err
		}
		return status, nil
	})
}

func (c *Coordinator) rolloutStatus(ctx context.Context, pub *ReleaseReceipt, contract string) (*RolloutStatus, error) {
	r, err := c.loadRollout(ctx, pub.ReceiptRef, "")
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, domain.NotFound("rollout review", contract)
	}
	return c.reviewStatus(ctx, pub, contract, r)
}

func (c *Coordinator) reviewStatus(ctx context.Context, pub *ReleaseReceipt, contract string, r *RolloutReview) (*RolloutStatus, error) {
	hash, err := r.digest()
	if err != nil {
		return nil, err
	}
	s := &RolloutStatus{Review: *r, SHA256: hash, CheckedAt: time.Now().UTC(), Outstanding: []string{}}
	d := r.Proposal.Document
	var from DeploymentBaselines
	for _, i := range d.Interfaces {
		if i.BaselineContractID != "" {
			from.ContractIDs = append(from.ContractIDs, i.BaselineContractID)
		} else {
			from.InitialInterfaces = append(from.InitialInterfaces, i.Name)
		}
	}
	t, err := c.compareRollout(ctx, contract, pub, from)
	if err != nil {
		return nil, err
	}
	s.CallerChanges = compareCallers(d.Evidence, t.Evidence)
	s.CallerChanges.BreakingCoverage = t.BreakingCoverage
	s.ScopeCurrent = t.complete() && t.ScopeSHA256 == d.Rollout.ScopeSHA256
	for _, o := range d.Obligations {
		decision := r.decision(o.ConsumerID)
		if o.Blocking && (decision == nil || decision.Response != domain.AckApproved) {
			s.Outstanding = append(s.Outstanding, o.ConsumerID)
		}
	}
	return s, nil
}

// Verify checks both independently retained digests. Apply source pins to
// the publication, and deployment and consumer pins to the direct review.
// Only the live server can establish whether its scope is still current.
func (s *RolloutStatus) Verify(pub *ReleaseReceipt, p ReleasePolicy, expected string) error {
	if s.SHA256 != expected || s.CheckedAt.IsZero() || !s.ScopeCurrent || s.Outstanding == nil || len(s.Outstanding) > 0 {
		return fmt.Errorf("rollout scope or digest has changed or required decisions are outstanding")
	}
	return s.Review.Verify(pub, p, expected)
}

// Verify checks the recorded decisions independently of release status.
// A valid historical review does not establish live deployment readiness.
func (r *RolloutReview) Verify(pub *ReleaseReceipt, p ReleasePolicy, expected string) error {
	original := p
	original.Deployment = DeploymentBaselines{}
	original.Consumers = nil
	original.TrustedChecks = nil
	original.RequireAuthenticated = true
	if err := pub.Verify(original); err != nil {
		return err
	}
	hash, err := r.digest()
	if err != nil || hash != expected {
		return fmt.Errorf("rollout does not match the pinned review")
	}
	proposal := r.Proposal
	d := proposal.Document
	target := pub.Document
	raw, err := json.Marshal(d)
	if err != nil || proposal.ID == "" || proposal.ID != d.ID || proposal.SHA256 != checksum(raw) ||
		d.Version != 1 || d.Phase != "rollout" || d.Decision != "pending" || d.ChangeSetID != "" ||
		d.Rollout == nil || d.Rollout.Publication != pub.ReceiptRef || !validDigest(d.Rollout.ScopeSHA256) {
		return fmt.Errorf("invalid rollout proposal for this publication")
	}
	if d.OwnerTeamID == "" || d.OwnerTeamID != target.OwnerTeamID || d.AuthenticatedBy == nil ||
		d.AuthenticatedBy.KeyID == "" || d.AuthenticatedBy.TeamID != d.OwnerTeamID {
		return fmt.Errorf("missing approval from the producer team")
	}
	if d.ServiceID != target.ServiceID || d.Service != target.Service || d.Environment != target.Environment ||
		d.CommitSHA != target.CommitSHA || len(d.Interfaces) != len(target.Interfaces) {
		return fmt.Errorf("rollout target does not match the publication")
	}
	if len(d.CoverageGaps) > 0 || d.Evidence.OmittedRows != 0 || d.Evidence.UnknownCallers {
		return fmt.Errorf("unresolved rollout coverage gaps")
	}
	if err := d.CheckBaselines(p.Deployment); err != nil {
		return err
	}
	for idx, i := range d.Interfaces {
		published := target.Interfaces[idx]
		if i.BaselineContractID == i.ContractID || i.BaselineContractID == "" && (p.RequireBaseline || published.BaselineContractID != "") {
			return fmt.Errorf("invalid starting contract for %q", i.Name)
		}
		published.BaselineContractID, published.BaselineVersion, published.Breaking = i.BaselineContractID, i.BaselineVersion, i.Breaking
		if published != i {
			return fmt.Errorf("rollout target differs from publication for %q", i.Name)
		}
	}
	var approved []Obligation
	for _, o := range d.Obligations {
		if !o.Blocking {
			continue
		}
		o, err := r.approvedObligation(o)
		if err != nil {
			return err
		}
		approved = append(approved, o)
	}
	if p.RequireBuildReview {
		if err := d.verifyBuildReview(approved); err != nil {
			return err
		}
	}
	if len(approved) != len(r.Decisions) {
		return fmt.Errorf("unexpected rollout response")
	}
	for _, id := range p.Consumers {
		if id == "" || !slices.ContainsFunc(approved, func(o Obligation) bool { return o.ConsumerID == id }) {
			return fmt.Errorf("required consumer %q did not approve this rollout", id)
		}
	}
	for _, trusted := range p.TrustedChecks {
		if err := trusted.verifyApproval(approved); err != nil {
			return err
		}
	}
	return nil
}

func (r *RolloutReview) approvedObligation(o Obligation) (Obligation, error) {
	a := r.decision(o.ConsumerID)
	if a == nil || a.Response != domain.AckApproved || a.ID == "" || a.Previous == "" ||
		a.ProposalSHA256 != r.Proposal.SHA256 || a.AuthenticatedBy.KeyID == "" ||
		a.AuthenticatedBy.TeamID != o.OwnerTeamID || o.OwnerTeamID == "" || a.RespondedAt.IsZero() {
		return Obligation{}, fmt.Errorf("missing rollout approval for %q", o.ConsumerID)
	}
	if err := verifyChecks(r.Proposal.Document, o, a.Previous, r.Proposal.SHA256, a.Attestations); err != nil {
		return Obligation{}, err
	}
	o.Satisfied, o.ResponseID, o.Response, o.Attestations = true, a.ID, a.Response, a.Attestations
	return o, nil
}
