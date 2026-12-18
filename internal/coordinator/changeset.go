package coordinator

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func versionLabel(version string) string {
	if version == "" {
		return "no active contract"
	}
	return "version " + version
}

// The first read identifies the producer. Re-read status and contents after
// acquiring the lock so two concurrent final approvals cannot both publish.
func (c *Coordinator) withPending(ctx context.Context, id string, consumerID string, fn func(*Coordinator, *domain.ChangeSet) error) (*domain.ChangeSet, error) {
	cs, err := c.store.GetChangeSet(ctx, id)
	if err != nil {
		return nil, err
	}
	err = c.store.WithServiceTx(ctx, cs.ServiceID, func(st store.Store) error {
		var err error
		cs, err = st.GetChangeSet(ctx, id)
		if err != nil {
			return err
		}
		if _, ok := domain.Caller(ctx); ok {
			serviceID := cs.ServiceID
			if consumerID != "" {
				serviceID = consumerID
			}
			svc, err := st.GetService(ctx, serviceID)
			if err != nil {
				return err
			}
			if consumerID != "" {
				err = domain.RequireOwner(ctx, svc.OwnerTeamID)
			} else {
				err = domain.RequireManager(ctx, svc.OwnerTeamID)
			}
			if err != nil {
				return err
			}
		}
		if cs.Status != domain.ChangeSetPending {
			return domain.Conflict("CHANGESET_NOT_PENDING", fmt.Sprintf("changeset is already %s", cs.Status))
		}
		tx := *c
		tx.store = st
		return fn(&tx, cs)
	})
	if err != nil {
		return nil, err
	}
	return cs, nil
}

// Acknowledge records a response and publishes on the last blocking approval.
func (c *Coordinator) Acknowledge(ctx context.Context, changeSetID, consumerServiceID string, resp domain.AckResponse, actor, notes string, deadline *time.Time) (*domain.ChangeSet, []domain.Contract, error) {
	result, err := c.Respond(ctx, changeSetID, ConsumerResponse{
		ConsumerServiceID: consumerServiceID, Response: resp, Actor: actor, Notes: notes, MigrationDeadline: deadline,
	})
	return result.ChangeSet, result.PublishedContracts, err
}

type ConsumerResponse struct {
	Attestations             []Attestation      `json:"attestations,omitempty"`
	ConsumerServiceID        string             `json:"consumer_service_id"`
	Response                 domain.AckResponse `json:"response"`
	Actor                    string             `json:"actor"`
	Notes                    string             `json:"notes"`
	MigrationDeadline        *time.Time         `json:"migration_deadline"`
	ExpectedAcknowledgmentID *string            `json:"expected_acknowledgment_id,omitempty"`
}

// ResponseResult identifies this write even if another reviewer responds
// before the client reloads the review.
type ResponseResult struct {
	ConsumerServiceID  string             `json:"consumer_service_id,omitempty"`
	Response           domain.AckResponse `json:"response,omitempty"`
	PublicationReceipt *ReceiptRef        `json:"publication_receipt,omitempty"`
	ChangeSet          *domain.ChangeSet  `json:"changeset"`
	PublishedContracts []domain.Contract  `json:"published_contracts"`
	AcknowledgmentID   string             `json:"acknowledgment_id,omitempty"`
}

// Respond can condition the update on the exact response the reviewer saw.
// "none" requires a first response. Legacy reviews without explicit release
// conditions still allow an unconditional update.
func (c *Coordinator) Respond(ctx context.Context, changeSetID string, in ConsumerResponse) (ResponseResult, error) {
	if in.ConsumerServiceID == "" {
		return ResponseResult{}, domain.InvalidInput("consumer_service_id is required")
	}
	if p, ok := domain.Caller(ctx); ok {
		in.Actor = p.Actor()
	}
	if id := in.ExpectedAcknowledgmentID; id != nil && strings.TrimSpace(*id) == "" {
		return ResponseResult{}, domain.InvalidInput("expected_acknowledgment_id must be a response ID or none")
	}
	switch in.Response {
	case domain.AckApproved, domain.AckBlocked, domain.AckMigrating:
	case domain.AckReady:
		if in.ExpectedAcknowledgmentID == nil {
			return ResponseResult{}, domain.InvalidInput("ready requires expected_acknowledgment_id. Send the current response ID or none")
		}
	default:
		return ResponseResult{}, domain.InvalidInput("response must be approved, ready, blocked or migrating")
	}
	ack := &domain.Acknowledgment{
		ChangeSetID: changeSetID, ConsumerServiceID: in.ConsumerServiceID, Response: in.Response,
		Actor: in.Actor, Notes: in.Notes, MigrationDeadline: in.MigrationDeadline,
	}
	return c.resolve(ctx, changeSetID, in.Actor, resolution{ack: ack, expected: in.ExpectedAcknowledgmentID, proofs: in.Attestations})
}

// ForcePublishChangeSet bypasses outstanding approvals with an audited reason.
func (c *Coordinator) ForcePublishChangeSet(ctx context.Context, changeSetID, actor, reason string) (*domain.ChangeSet, []domain.Contract, error) {
	result, err := c.ForcePublishResult(ctx, changeSetID, actor, reason)
	return result.ChangeSet, result.PublishedContracts, err
}

// ForcePublishResult also returns the receipt created with the audited override.
func (c *Coordinator) ForcePublishResult(ctx context.Context, changeSetID, actor, reason string) (ResponseResult, error) {
	if p, ok := domain.Caller(ctx); ok {
		if !p.Admin {
			return ResponseResult{}, domain.ErrForbidden
		}
		actor = p.Actor()
	}
	if strings.TrimSpace(reason) == "" {
		return ResponseResult{}, domain.InvalidInput("reason is required for force-publish")
	}
	return c.resolve(ctx, changeSetID, actor, resolution{override: reason})
}

func (c *Coordinator) recordResponse(ctx context.Context, cs *domain.ChangeSet, ack *domain.Acknowledgment, expected *string, proofs []Attestation) (bool, error) {
	outstanding := map[string]bool{}
	var affected *domain.AffectedService
	for _, a := range cs.AffectedServices {
		if a.ServiceID == ack.ConsumerServiceID {
			if len(a.Requirements) > 0 && expected == nil {
				return false, domain.InvalidInput("a release condition requires expected_acknowledgment_id. Review the current response and send its ID, or none for a first response")
			}
			affected = &a
		}
		if a.Blocking {
			outstanding[a.ServiceID] = true
		}
	}
	if affected == nil {
		return false, domain.InvalidInput("only an affected consumer can acknowledge this ChangeSet")
	}
	if !affected.Blocking && ack.Response == domain.AckReady {
		return false, domain.InvalidInput("only a required consumer can reserve publication for the producer")
	}
	// The producer transaction serializes this read with other responses,
	// their audit events and any resulting publication. Never count the
	// previous approval of the consumer whose response is being replaced.
	acks, err := c.store.ListAcknowledgments(ctx, cs.ID)
	if err != nil {
		return false, err
	}
	previous := "none"
	for _, a := range acks {
		if a.ConsumerServiceID == ack.ConsumerServiceID {
			if a.Response == domain.AckReady && expected == nil {
				return false, domain.InvalidInput("replacing a ready response requires expected_acknowledgment_id")
			}
			previous = a.ID
		} else if a.Response.Consents() {
			delete(outstanding, a.ConsumerServiceID)
		}
	}
	if expected != nil && *expected != previous {
		return false, domain.Conflict("ACKNOWLEDGMENT_STALE", "This consumer's response changed. Review the latest response before submitting again.")
	}
	if ack.Response.Consents() {
		if err := c.verifyResponse(ctx, cs, *affected, previous, proofs); err != nil {
			return false, err
		}
	} else if len(proofs) != 0 {
		return false, domain.InvalidInput("signed consumer checks can accompany only an approval")
	}
	consumer, err := c.store.GetService(ctx, ack.ConsumerServiceID)
	if err != nil {
		return false, err
	}
	ack.ConsumerTeamID = consumer.OwnerTeamID
	if err := c.store.UpsertAcknowledgment(ctx, ack); err != nil {
		return false, err
	}
	event := &domain.AuditEvent{
		EntityType: "changeset", EntityID: cs.ID, Action: "changeset.acknowledged", Actor: ack.Actor, ActorType: "human",
		Payload: map[string]any{
			"consumer_service_id": consumer.ID, "consumer_team_id": consumer.OwnerTeamID, "consumer_service": consumer.Name, "response": ack.Response, "notes": ack.Notes, "migration_deadline": ack.MigrationDeadline,
			"acknowledgment_id": ack.ID, "previous_acknowledgment_id": previous,
		},
	}
	if len(proofs) > 0 {
		event.Payload["attestations"] = proofs
	}
	if err := c.store.AppendAuditEvent(ctx, event); err != nil {
		return false, err
	}
	delete(outstanding, ack.ConsumerServiceID)
	return ack.Response == domain.AckApproved && len(outstanding) == 0 && !needsProducer(acks, ack.ConsumerServiceID), nil
}

type resolution struct {
	ack          *domain.Acknowledgment
	expected     *string
	proofs       []Attestation
	override     string
	finalization string
}

func (c *Coordinator) resolve(ctx context.Context, id, actor string, request resolution) (ResponseResult, error) {
	ack, reason := request.ack, request.override
	var receipt *ReceiptRef
	var contracts []domain.Contract
	var a assessment
	var consumerID string
	if ack != nil {
		consumerID = ack.ConsumerServiceID
	}
	cs, err := c.withPending(ctx, id, consumerID, func(tx *Coordinator, cs *domain.ChangeSet) error {
		var err error
		a, err = tx.assess(ctx, cs, request.finalization != "")
		if err != nil {
			return err
		}
		if conflict := a.conflict(cs); conflict != nil {
			return domain.Conflict(conflict.Code, conflict.Message)
		}
		switch {
		case ack != nil:
			ready, err := tx.recordResponse(ctx, cs, ack, request.expected, request.proofs)
			// Keep the approval on file, but do not auto-publish when a broken
			// operation has observed traffic and no identifiable caller.
			if err != nil || !ready || len(a.current.CoverageGaps) > 0 {
				return err
			}
		case request.finalization != "":
			if err := tx.confirmFinalization(ctx, cs, a.current, request.finalization); err != nil {
				return err
			}
		case reason == "":
			return domain.InvalidInput("publication requires an approval, producer confirmation or an explicit override")
		}
		svc, err := tx.store.GetService(ctx, cs.ServiceID)
		if err != nil {
			return err
		}
		contracts, err = tx.publishChanges(ctx, svc, a.changes, actor, cs.CommitSHA)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		cs.ResolvedAt = &now
		cs.Status = domain.ChangeSetPublished
		event := &domain.AuditEvent{
			EntityType: "changeset", EntityID: id, Action: "changeset.published", Actor: actor, ActorType: "system",
			Payload: map[string]any{"commit_sha": cs.CommitSHA, "contracts": len(contracts), "compatibility_modes": publishedModes(a.changes), "replaced_baselines": replacedBaselines(a.changes)},
		}
		if request.finalization != "" {
			event.Payload["finalization_token"] = request.finalization
			event.ActorType = "human"
			if p, ok := domain.Caller(ctx); ok && p.Agent {
				event.ActorType = "agent"
			}
		}
		if reason != "" {
			cs.ForcePublished = true
			cs.ForceReason = reason
			event.Action = "changeset.force_published"
			event.ActorType = "human"
			event.Payload["reason"] = reason
		}
		if err := tx.store.UpdateChangeSet(ctx, cs); err != nil {
			return err
		}
		receipt, err = tx.recordRelease(ctx, svc, cs.ID, cs.CommitSHA, a.current, a.changes, contracts, event)
		return err
	})
	if err != nil {
		return ResponseResult{}, err
	}
	if cs.ForcePublished {
		c.notifyChangeSet(ctx, "contract.force_published", cs, fmt.Sprintf("ChangeSet *%s* for *%s* was force-published by %s. Reason: %s", cs.Title, cs.ServiceName, actor, reason))
	} else if cs.Status == domain.ChangeSetPublished {
		c.notifyChangeSet(ctx, "changeset.resolved", cs, fmt.Sprintf("All consumers approved ChangeSet *%s* for *%s*. Published %d contract(s).", cs.Title, cs.ServiceName, len(contracts)))
	}
	result := ResponseResult{ChangeSet: a.pendingView(cs), PublishedContracts: contracts, PublicationReceipt: receipt}
	if ack != nil {
		result.AcknowledgmentID, result.ConsumerServiceID, result.Response = ack.ID, ack.ConsumerServiceID, ack.Response
	}
	return result, nil
}

// WithdrawChangeSet also works for proposals whose baseline has moved.
func (c *Coordinator) WithdrawChangeSet(ctx context.Context, changeSetID, actor string) (*domain.ChangeSet, error) {
	return c.withPending(ctx, changeSetID, "", func(tx *Coordinator, cs *domain.ChangeSet) error {
		return tx.withdraw(ctx, cs, actor, "")
	})
}

func (c *Coordinator) withdraw(ctx context.Context, cs *domain.ChangeSet, actor, replacementID string) error {
	now := time.Now().UTC()
	cs.Status = domain.ChangeSetWithdrawn
	cs.ResolvedAt = &now
	if err := c.store.UpdateChangeSet(ctx, cs); err != nil {
		return err
	}
	event := &domain.AuditEvent{EntityType: "changeset", EntityID: cs.ID, Action: "changeset.withdrawn", Actor: actor, ActorType: "human"}
	if replacementID != "" {
		event.Payload = map[string]any{"replacement_changeset_id": replacementID}
	}
	return c.store.AppendAuditEvent(ctx, event)
}

// RefreshChangeSet replaces a review when its consumer impact has changed.
// The old responses stay on the old ID. Even an empty reviewer set cannot
// cause an implicit publication during a refresh.
func (c *Coordinator) RefreshChangeSet(ctx context.Context, id, actor string) (*domain.ChangeSet, error) {
	var replacement *domain.ChangeSet
	_, err := c.withPending(ctx, id, "", func(tx *Coordinator, old *domain.ChangeSet) error {
		a, err := tx.assess(ctx, old, false)
		if err != nil {
			return err
		}
		conflict := a.conflict(old)
		if conflict == nil {
			return domain.Conflict("CHANGESET_CURRENT", "The current review still applies. No approvals were reset.")
		}
		if conflict.Code != "CHANGESET_IMPACT_CHANGED" {
			return domain.Conflict(conflict.Code, conflict.Message)
		}
		check := a.current
		// A recheck treats a version-only legacy edit as a no-op. Refresh
		// keeps the reviewed versions, including explicit overrides.
		for i, ch := range a.changes {
			check.Changes[i].ProposedVersion = ch.ProposedVersion
		}
		replacement, err = tx.replaceReview(ctx, old, actor, old.CommitSHA, check, check.Changes)
		return err
	})
	if err != nil {
		return nil, err
	}
	c.notifyReplacement(ctx, replacement, id)
	return replacement, nil
}

func (c *Coordinator) notifyReplacement(ctx context.Context, replacement *domain.ChangeSet, id string) {
	c.notifyChangeSet(ctx, "changeset.created", replacement, fmt.Sprintf("Review refreshed for %s. ChangeSet %s replaces %s. Previous approvals do not carry over.", replacement.ServiceName, replacement.ID, id))
}

// replaceReview runs inside withPending. Both transitions and their linked
// audit entries must commit together, with notifications only after commit.
func (c *Coordinator) replaceReview(ctx context.Context, old *domain.ChangeSet, actor, commitSHA string, check *CheckResult, changes []domain.InterfaceChange) (*domain.ChangeSet, error) {
	svc, err := c.store.GetService(ctx, old.ServiceID)
	if err != nil {
		return nil, err
	}
	replacement := &domain.ChangeSet{
		ServiceID: old.ServiceID, ServiceName: svc.Name, Title: old.Title, Description: old.Description,
		SourceRef: old.SourceRef, CommitSHA: commitSHA, Status: domain.ChangeSetPending, ChangeType: check.ChangeType,
		ProposedByTeamID: svc.OwnerTeamID, ProposedByActor: old.ProposedByActor, ExpiresAt: old.ExpiresAt,
		Changes: changes, AffectedServices: check.AffectedServices,
	}
	existing, err := c.pendingMatch(ctx, replacement)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, domain.Conflict("CHANGESET_ALREADY_PENDING", fmt.Sprintf("An updated review already exists. Use ChangeSet %s.", existing.ID))
	}
	if _, err := c.createReview(ctx, svc, replacement, check, actor, "human", old.ID); err != nil {
		return nil, err
	}
	if err := c.withdraw(ctx, old, actor, replacement.ID); err != nil {
		return nil, err
	}
	return replacement, nil
}

func (c *Coordinator) createReview(ctx context.Context, svc *domain.Service, cs *domain.ChangeSet, check *CheckResult, actor, actorType, previousID string) (*ReceiptRef, error) {
	if err := c.store.CreateChangeSet(ctx, cs); err != nil {
		return nil, err
	}
	payload := map[string]any{
		"service": cs.ServiceName, "affected_services": len(cs.AffectedServices), "source_ref": cs.SourceRef, "commit_sha": cs.CommitSHA,
	}
	if previousID != "" {
		payload["replaces_changeset_id"] = previousID
	}
	return c.recordRelease(ctx, svc, cs.ID, cs.CommitSHA, check, cs.Changes, nil, &domain.AuditEvent{
		EntityType: "changeset", EntityID: cs.ID, Action: "changeset.created", Actor: actor, ActorType: actorType, Payload: payload,
	})
}

// Repeated CI runs and repository polls should reuse the outstanding review.
// Call counts and ordering can change without changing the review decision.
func (c *Coordinator) pendingMatch(ctx context.Context, proposed *domain.ChangeSet) (*domain.ChangeSet, error) {
	filter := store.ChangeSetFilter{ServiceID: proposed.ServiceID, Status: domain.ChangeSetPending, Limit: 50}
	for {
		page, err := c.store.ListChangeSets(ctx, filter)
		if err != nil {
			return nil, err
		}
		for i := range page {
			if sameProposal(&page[i], proposed) {
				return &page[i], nil
			}
		}
		if len(page) < filter.Limit {
			return nil, nil
		}
		filter.Offset += len(page)
	}
}

func sameProposal(a, b *domain.ChangeSet) bool {
	if a.ProposedByTeamID != b.ProposedByTeamID || a.SourceRef != b.SourceRef || a.CommitSHA != b.CommitSHA || a.ProposedByActor != b.ProposedByActor || a.Title != b.Title || a.Description != b.Description ||
		len(a.Changes) != len(b.Changes) {
		return false
	}
	byName := make(map[string]domain.InterfaceChange, len(a.Changes))
	for _, ch := range a.Changes {
		byName[ch.InterfaceName] = ch
	}
	for _, ch := range b.Changes {
		prev, ok := byName[ch.InterfaceName]
		if !ok || prev.CompatibilityMode != ch.CompatibilityMode || prev.InterfaceID != ch.InterfaceID || prev.Protocol != ch.Protocol || prev.CurrentVersion != ch.CurrentVersion ||
			prev.ProposedVersion != ch.ProposedVersion || prev.RawSpec != ch.RawSpec || !reflect.DeepEqual(prev.Guarantees, ch.Guarantees) ||
			hasBuildReview(prev.Diff) != hasBuildReview(ch.Diff) || !sameBreakingChanges(prev.Diff, ch.Diff) {
			return false
		}
	}
	return sameImpact(a.AffectedServices, b.AffectedServices)
}

// Compare the work under review, ignoring telemetry counts, sort order of
// consumers, and editorial changes to the instructions. Legacy reviews lack
// per-field steps, so retain their original operation-level comparison.
func sameImpact(before, after []domain.AffectedService) bool {
	if len(before) != len(after) {
		return false
	}
	byConsumer := make(map[string]domain.AffectedService, len(before))
	for _, svc := range before {
		byConsumer[svc.ServiceID] = svc
	}
	for _, svc := range after {
		prev, ok := byConsumer[svc.ServiceID]
		if !ok || !sameConsumerImpact(prev, svc) {
			return false
		}
	}
	return true
}

func sameConsumerImpact(prev, svc domain.AffectedService) bool {
	return sameRequirements(prev.Requirements, svc.Requirements) && prev.Blocking == svc.Blocking && prev.OwnerTeamID == svc.OwnerTeamID && slices.Equal(prev.AffectedOperations, svc.AffectedOperations) &&
		(len(prev.MigrationSteps) == 0 || slices.EqualFunc(prev.MigrationSteps, svc.MigrationSteps, sameStep))
}

func sameStep(a, b domain.MigrationStep) bool {
	return stepIdentity(a) == stepIdentity(b)
}

func stepIdentity(s domain.MigrationStep) domain.MigrationStep {
	// These fields help a reviewer find the work but do not change it.
	s.Message, s.Action, s.CallSite = "", "", ""
	return s
}
