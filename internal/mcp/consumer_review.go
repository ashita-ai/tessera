package mcp

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

type inboxItem struct {
	store.PendingSummary
	Review map[string]any `json:"review_arguments"`
}
type inboxPage struct {
	ConsumerID  string         `json:"consumer_id"`
	Consumer    string         `json:"consumer"`
	Environment string         `json:"environment"`
	Guidance    string         `json:"guidance"`
	Items       []inboxItem    `json:"items"`
	Next        map[string]any `json:"next_arguments,omitempty"`
}

func inboxSummary(q *coordinator.ConsumerInbox, limit int) inboxPage {
	p := inboxPage{ConsumerID: q.ConsumerID, Consumer: q.Consumer, Environment: q.Environment, Items: []inboxItem{},
		Guidance: "Recorded assignments only. New callers may be absent. Use review_arguments with tessera_get_changeset for current work."}
	for _, item := range q.Items {
		p.Items = append(p.Items, inboxItem{PendingSummary: item, Review: map[string]any{"consumer_id": q.ConsumerID, "changeset_id": item.ID}})
	}
	if q.NextAfterID != "" {
		p.Next = map[string]any{"consumer_id": q.ConsumerID, "limit": limit, "after_id": q.NextAfterID}
	}
	return p
}

type consumerReviewPage struct {
	coordinator.ConsumerReview
	ReviewID         string         `json:"review_id"`
	Steps            int            `json:"step_count"`
	Requirements     int            `json:"requirement_count"`
	Operations       int            `json:"operation_count"`
	VerificationKeys int            `json:"verification_key_count"`
	MoreFields       []fieldLookup  `json:"more_fields,omitempty"`
	Offset           int            `json:"offset"`
	Next             map[string]any `json:"next_arguments,omitempty"`
}

type fieldLookup struct {
	DependencyID string         `json:"dependency_id"`
	Omitted      int            `json:"omitted_fields"`
	Inspect      map[string]any `json:"inspect_arguments"`
}

func consumerPage(r *coordinator.ConsumerReview, actionOnly bool, expected string, limit, offset int) (*consumerReviewPage, error) {
	// Pin all hidden pages as well as the response ID. Live counters are
	// samples, and are not involved in paging or eligibility.
	v := *r
	if r.Impact != nil {
		impact := *r.Impact
		impact.ObservedCalls = 0
		v.Impact = &impact
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	id := fmt.Sprintf("%x", sha256.Sum256(b))
	if expected != "" && expected != id {
		return nil, domain.Conflict("CONSUMER_REVIEW_CHANGED", "The consumer review changed. Re-read it from the first page before acting.")
	}
	p := &consumerReviewPage{ConsumerReview: *r, ReviewID: id, Offset: offset}
	if r.Impact == nil {
		return p, nil
	}
	impact := *r.Impact
	p.Steps, p.Requirements, p.Operations = len(impact.MigrationSteps), len(impact.Requirements), len(impact.AffectedOperations)
	// The same keys appear in the paged requirements. Avoid returning all
	// of them again through the unpaged action, even for a large interface.
	keys := make(map[string]bool)
	for _, req := range impact.Requirements {
		if req.Trigger.Signed() {
			keys[req.VerificationKey] = true
		}
	}
	p.VerificationKeys = len(keys)
	p.NextAction.SignedCheck = nil
	total := max(p.Steps, p.Requirements, p.Operations)
	end := total
	if offset < total && limit < total-offset {
		end = offset + limit
	}
	if actionOnly {
		p.Impact = nil
		end = 0
	} else {
		impact.MigrationSteps = transitionSlice(impact.MigrationSteps, offset, limit)
		impact.AffectedOperations = transitionSlice(impact.AffectedOperations, offset, limit)
		impact.Requirements = slices.Clone(transitionSlice(impact.Requirements, offset, limit))
		for i := range impact.Requirements {
			req := &impact.Requirements[i]
			if n := len(req.UsedFields); n > 12 {
				req.UsedFields = req.UsedFields[:12]
				p.MoreFields = append(p.MoreFields, fieldLookup{DependencyID: req.DependencyID, Omitted: n - 12,
					Inspect: map[string]any{"service": r.ProducerID, "section": "fields", "dependency_id": req.DependencyID}})
			}
		}
		p.Impact = &impact
	}
	if end < total {
		p.Next = map[string]any{"consumer_id": r.ConsumerID, "changeset_id": r.ChangeSetID, "offset": end, "limit": limit, "expected_review": id}
	}
	return p, nil
}
