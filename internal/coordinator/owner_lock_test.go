package coordinator_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

// Pause after the coordinator finishes writing, just before SQL commits.
type beforeCommitStore struct {
	store.Store
	check func()
}

func (s beforeCommitStore) WithServiceTx(ctx context.Context, id string, fn func(store.Store) error) error {
	return s.Store.WithServiceTx(ctx, id, func(tx store.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		s.check()
		return nil
	})
}

func TestPostgresApprovalProtectsEveryConsumerOwner(t *testing.T) {
	dsn := os.Getenv("TESSERA_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("requires PostgreSQL row locks")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	st, err := sqlstore.Open(ctx, dsn)
	requireOK(t, err)
	defer st.Close()
	reg := engine.NewRegistry(openapi.New())
	c := coordinator.New(st, reg, nil, false)
	producer, first, last := impactService(t, st), impactService(t, st), impactService(t, st)
	_, err = c.Publish(ctx, submission(producer, ordersHTTPv1))
	requireOK(t, err)
	for _, caller := range []string{first, last} {
		requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
			ProducerServiceID: producer, ConsumerServiceID: caller, OperationKey: "GET /orders/{id}",
		}))
	}
	proposal, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
	requireOK(t, err)
	if proposal.ChangeSet == nil || len(proposal.AffectedServices) != 2 {
		t.Fatal("missing both reviewers")
	}
	id := proposal.ChangeSet.ID
	_, _, err = c.Acknowledge(ctx, id, first, domain.AckApproved, "first", "", nil)
	requireOK(t, err)

	// Simulate an overlapping transaction for the opposite producer.
	// Neither side should wait for a row held by the other.
	requireOK(t, st.WithServiceTx(ctx, first, func(tx store.Store) error {
		_, _, err := c.Acknowledge(ctx, id, last, domain.AckApproved, "last", "", nil)
		requireReviewConflict(t, err, "SERVICE_BUSY")
		return nil
	}))
	acks, err := st.ListAcknowledgments(ctx, id)
	requireOK(t, err)
	if len(acks) != 1 || acks[0].ConsumerServiceID != first {
		t.Fatalf("contended approval changed saved responses: %+v", acks)
	}

	other, err := sql.Open("pgx", dsn)
	requireOK(t, err)
	defer other.Close()
	checked := false
	retry := coordinator.New(beforeCommitStore{st, func() {
		checked = true
		for _, consumer := range []string{first, last} {
			// An owner edit takes NO KEY UPDATE. The weaker key-share lock
			// taken automatically by an acknowledgment FK would allow it.
			_, err := other.ExecContext(ctx, "SELECT id FROM services WHERE id = $1 FOR NO KEY UPDATE NOWAIT", consumer)
			var problem *pgconn.PgError
			if !errors.As(err, &problem) || problem.Code != "55P03" {
				t.Fatalf("owner %s was mutable during approval, lock result: %v", consumer, err)
			}
		}
	}}, reg, nil, false)
	cs, published, err := retry.Acknowledge(ctx, id, last, domain.AckApproved, "last", "", nil)
	requireOK(t, err)
	if !checked || cs.Status != domain.ChangeSetPublished || len(published) != 1 {
		t.Fatalf("retry failed to publish: %+v", cs)
	}
}
