package coordinator

import (
	"context"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// deploymentReview selects the latest review and its live reassessment
// inside a single snapshot. Only one status can apply to the deployment.
type deploymentReview struct {
	publication *ReleaseReceipt
	status      *ReleaseStatus
	rollout     *RolloutStatus
}

func (tx *Coordinator) deploymentReview(ctx context.Context, contract string, from DeploymentBaselines) (*deploymentReview, error) {
	if contract == "" || !from.Specified() {
		return nil, domain.InvalidInput("Supply a contract and the actual deployed baselines.")
	}
	pub, err := tx.GetReceipt(ctx, store.ReleaseLookup{ContractID: contract})
	if err != nil {
		return nil, err
	}
	r, err := tx.loadRollout(ctx, pub.ReceiptRef, "")
	if err != nil {
		return nil, err
	}
	d := pub.Document
	if r != nil {
		d = r.Proposal.Document
	}
	if err := d.CheckBaselines(from); err != nil {
		return nil, domain.Conflict("RELEASE_BASELINE_MISMATCH", err.Error()+". Inspect section=transition with the deployed baselines.")
	}
	result := &deploymentReview{publication: pub}
	if r != nil {
		result.rollout, err = tx.reviewStatus(ctx, pub, contract, r)
	} else {
		result.status, err = tx.publicationStatus(ctx, contract, pub)
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

// DeploymentCallers compares the applicable review with today's links.
// The caller supplies independent deployment pins, including first versions.
type DeploymentCallers struct {
	Publication  ReceiptRef    `json:"publication"`
	ContractID   string        `json:"contract_id"`
	Proposal     *ReceiptRef   `json:"proposal,omitempty"`
	ReviewSHA256 string        `json:"review_sha256,omitempty"`
	Status       string        `json:"status"`
	Summary      CallerChanges `json:"caller_changes"`
}

func (c *Coordinator) DeploymentCallers(ctx context.Context, contract string, from DeploymentBaselines) (*DeploymentCallers, error) {
	return readSnapshot(ctx, c, func(tx *Coordinator) (*DeploymentCallers, error) {
		review, err := tx.deploymentReview(ctx, contract, from)
		if err != nil {
			return nil, err
		}
		report := &DeploymentCallers{Publication: review.publication.ReceiptRef, ContractID: contract}
		if s := review.rollout; s != nil {
			report.Proposal = &s.Review.Proposal.ReceiptRef
			report.ReviewSHA256 = s.SHA256
			report.Status = "rollout"
			if !s.ScopeCurrent {
				report.Status = "stale_rollout"
			}
			report.Summary = *s.CallerChanges
		} else {
			if review.status.CallerChanges == nil {
				return nil, domain.Conflict("CALLER_COMPARISON_UNAVAILABLE", "The publication could not be reassessed. Check section=current for holds.")
			}
			report.Status = "publication"
			if !review.status.Current {
				report.Status = "publication_held"
			}
			report.Summary = *review.status.CallerChanges
		}
		return report, nil
	})
}
