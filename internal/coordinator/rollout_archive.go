package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// RolloutArchive contains no live claims. The event ID is derived from
// the last record in the review, which also binds it to the digest.
type RolloutArchive struct {
	EventID string        `json:"event_id"`
	SHA256  string        `json:"review_sha256"`
	Review  RolloutReview `json:"review"`
}

func (r *RolloutReview) EventID() string {
	if len(r.Decisions) == 0 {
		return r.Proposal.ID
	}
	return r.Decisions[len(r.Decisions)-1].ID
}

func (c *Coordinator) RolloutAt(ctx context.Context, contract, event string) (*RolloutArchive, error) {
	if event == "" {
		return nil, domain.InvalidInput("Supply a rollout event ID.")
	}
	return readSnapshot(ctx, c, func(tx *Coordinator) (*RolloutArchive, error) {
		pub, err := tx.GetReceipt(ctx, store.ReleaseLookup{ContractID: contract})
		if err != nil {
			return nil, err
		}
		r, err := tx.loadRollout(ctx, pub.ReceiptRef, event)
		if err != nil {
			return nil, err
		}
		if r == nil || r.EventID() != event {
			return nil, domain.NotFound("rollout event", event)
		}
		digest, err := r.digest()
		if err != nil {
			return nil, err
		}
		return &RolloutArchive{EventID: event, SHA256: digest, Review: *r}, nil
	})
}

// Match the exact exported representation, allowing whitespace only.
// Live status responses are deliberately a different format.
func DecodeRolloutArchive(raw []byte) (*RolloutArchive, error) {
	var compact bytes.Buffer
	var a RolloutArchive
	if json.Compact(&compact, raw) != nil || json.Unmarshal(raw, &a) != nil {
		return nil, fmt.Errorf("expected a saved rollout from release rollout show --at-event")
	}
	encoded, err := json.Marshal(a)
	if err != nil || !bytes.Equal(compact.Bytes(), encoded) {
		return nil, fmt.Errorf("unexpected rollout archive encoding. Use the original JSON from Tessera")
	}
	digest, err := a.Review.digest()
	if err != nil || a.EventID == "" || a.EventID != a.Review.EventID() || a.SHA256 != digest {
		return nil, fmt.Errorf("rollout event or review digest mismatch")
	}
	return &a, nil
}
