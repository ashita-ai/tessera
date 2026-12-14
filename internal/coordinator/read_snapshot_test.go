package coordinator_test

import (
	"context"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

// Interleave the final approval after the status read, before loading
// responses or published contracts. Use a separate pool, as two independent
// Tessera processes would.
type afterStatusRead struct {
	store.Store
	approve func() error
}

func (s afterStatusRead) WithSnapshot(ctx context.Context, fn func(store.Store) error) error {
	return s.Store.WithSnapshot(ctx, func(snapshot store.Store) error {
		return fn(afterStatusRead{snapshot, s.approve})
	})
}

func (s afterStatusRead) GetChangeSet(ctx context.Context, id string) (*domain.ChangeSet, error) {
	cs, err := s.Store.GetChangeSet(ctx, id)
	if err == nil && cs.Status == domain.ChangeSetPending {
		err = s.approve()
	}
	return cs, err
}

func TestReviewReadsOneRevisionAcrossFinalApproval(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			reader, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer reader.Close()
			writer, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer writer.Close()
			reg := engine.NewRegistry(openapi.New())
			c := coordinator.New(writer, reg, nil, false)
			producer, consumer := impactService(t, writer), impactService(t, writer)
			_, err = c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			requireOK(t, writer.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: consumer, ProducerServiceID: producer, OperationKey: "GET /orders/{id}"}))
			res, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
			requireOK(t, err)
			if res.ChangeSet == nil {
				t.Fatal("expected pending change")
			}
			id := res.ChangeSet.ID
			overlap := coordinator.New(afterStatusRead{reader, func() error {
				_, _, err := c.Acknowledge(ctx, id, consumer, domain.AckApproved, "reviewer", "verified", nil)
				return err
			}}, reg, nil, false)
			before, err := overlap.GetReview(ctx, id)
			requireOK(t, err)
			if before.ChangeSet.Status != domain.ChangeSetPending || len(before.Acknowledgments) != 0 || before.Conflict != nil {
				t.Fatalf("review combined different revisions: %+v", before)
			}
			after, err := coordinator.New(reader, reg, nil, false).GetReview(ctx, id)
			requireOK(t, err)
			if after.ChangeSet.Status != domain.ChangeSetPublished || len(after.Acknowledgments) != 1 || after.Conflict != nil {
				t.Fatalf("subsequent review missed publication: %+v", after)
			}
		})
	}
}
