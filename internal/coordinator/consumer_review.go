package coordinator

import (
	"context"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// ConsumerReview answers one service's question about a proposal. Only an
// unchanged pending proposal supplies current work and response preconditions.
// Reading a review never gives the reader authority to respond.
type ConsumerReview struct {
	ChangeSetID   string                  `json:"changeset_id"`
	Status        domain.ChangeSetStatus  `json:"status"`
	ProducerID    string                  `json:"producer_id"`
	Producer      string                  `json:"producer"`
	CommitSHA     string                  `json:"commit_sha,omitempty"`
	Proposal      *ReceiptRef             `json:"proposal_receipt,omitempty"`
	ReplacementID string                  `json:"replacement_changeset_id,omitempty"`
	ConsumerID    string                  `json:"consumer_id"`
	Consumer      string                  `json:"consumer"`
	State         string                  `json:"state"`
	ConflictCode  string                  `json:"conflict_code,omitempty"`
	CoverageGaps  int                     `json:"coverage_gap_count,omitempty"`
	Response      domain.AckResponse      `json:"response,omitempty"`
	Deadline      *time.Time              `json:"migration_deadline,omitempty"`
	PreviousID    string                  `json:"previous_response_id,omitempty"`
	FinalApproval bool                    `json:"approval_can_publish"`
	NextAction    ReviewAction            `json:"next_action"`
	Impact        *domain.AffectedService `json:"impact,omitempty"`
}

// GetConsumerReview reuses the assessment that validates a full review.
// Stored migration steps can refer to an old call site even when the
// underlying obligation has not changed.
func (c *Coordinator) GetConsumerReview(ctx context.Context, id, consumerID string) (*ConsumerReview, error) {
	return readSnapshot(ctx, c, func(s *Coordinator) (*ConsumerReview, error) {
		svc, err := s.store.GetService(ctx, consumerID)
		if err != nil {
			return nil, err
		}
		r, check, err := s.getReview(ctx, id)
		if err != nil {
			return nil, err
		}
		cs := r.ChangeSet
		out := &ConsumerReview{ChangeSetID: cs.ID, Status: cs.Status, ProducerID: cs.ServiceID, Producer: cs.ServiceName, CommitSHA: cs.CommitSHA,
			Proposal: r.ProposalReceipt, ReplacementID: r.ReplacementChangeSetID, ConsumerID: svc.ID, Consumer: svc.Name,
			CoverageGaps: len(r.CoverageGaps), NextAction: r.NextAction}
		if r.Conflict != nil {
			out.State = "conflict"
			out.ConflictCode = r.Conflict.Code
			return out, nil
		}
		if cs.Status != domain.ChangeSetPending {
			out.State = "closed"
			return out, nil
		}

		_, outstanding := outstandingWork(check.AffectedServices, r.Acknowledgments)
		out.NextAction = ReviewAction{Path: r.NextAction.Path, Attention: "none", OtherOutstandingConsumers: outstanding}
		for i := range check.AffectedServices {
			if check.AffectedServices[i].ServiceID == svc.ID {
				out.Impact = &check.AffectedServices[i]
				break
			}
		}
		if out.Impact == nil {
			out.State = "outside_scope"
			out.NextAction.Kind = out.State
			return out, nil
		}
		out.PreviousID = "none"
		for _, ack := range r.Acknowledgments {
			if ack.ConsumerServiceID == svc.ID {
				out.PreviousID, out.Response, out.Deadline = ack.ID, ack.Response, ack.MigrationDeadline
				break
			}
		}
		if !out.Impact.Blocking || out.Response == domain.AckApproved {
			out.FinalApproval = outstanding == 0 && out.CoverageGaps == 0
			out.State = "advisory"
			if out.Response == domain.AckApproved {
				out.State = "approved"
			}
			out.NextAction.Kind = out.State
			return out, nil
		}
		out.State = "required"
		if out.Response != "" {
			out.State = string(out.Response)
		}
		// Unattributed calls can hold publication even after the last approval.
		// Keep that separate from the checks an individual consumer can perform.
		out.FinalApproval = outstanding == 1 && out.CoverageGaps == 0
		a := ReviewAction{Path: r.NextAction.Path, Attention: "mechanical", ServiceID: cs.ServiceID, ServiceName: cs.ServiceName, OtherOutstandingConsumers: outstanding - 1}
		r.NextAction = r.consumerAction(a, workFor(out.Impact, out.Response))
		if err := s.loadProducerOwner(ctx, r); err != nil {
			return nil, err
		}
		out.NextAction = r.NextAction
		return out, nil
	})
}

// ConsumerInbox enumerates proposals that named the consumer when opened.
// Later additions to the graph require reassessment by the producer.
type ConsumerInbox struct {
	ConsumerID  string                 `json:"consumer_id"`
	Consumer    string                 `json:"consumer"`
	Environment string                 `json:"environment"`
	Items       []store.PendingSummary `json:"items"`
	NextAfterID string                 `json:"next_after_id,omitempty"`
}

func (c *Coordinator) ConsumerInbox(ctx context.Context, consumerID, afterID string, limit int) (*ConsumerInbox, error) {
	if limit < 1 || limit > 200 {
		return nil, domain.InvalidInput("limit must be between 1 and 200")
	}
	return readSnapshot(ctx, c, func(s *Coordinator) (*ConsumerInbox, error) {
		svc, err := s.store.GetService(ctx, consumerID)
		if err != nil {
			return nil, err
		}
		items, err := s.store.ListPendingSummaries(ctx, store.PendingFilter{ConsumerID: svc.ID, AfterID: afterID, Limit: limit + 1})
		if err != nil {
			return nil, err
		}
		page := &ConsumerInbox{ConsumerID: svc.ID, Consumer: svc.Name, Environment: svc.Environment, Items: items}
		if len(items) > limit {
			page.Items = items[:limit]
			page.NextAfterID = items[limit-1].ID
		}
		return page, nil
	})
}
