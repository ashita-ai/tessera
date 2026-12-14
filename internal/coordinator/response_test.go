package coordinator_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestConcurrentConsumerResponses(t *testing.T) {
	for name, url := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, url)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			service := func() string {
				s := domain.Service{Name: uuid.NewString()}
				requireOK(t, st.CreateService(ctx, &s))
				return s.ID
			}
			producer, consumer := service(), service()
			initial, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
				ConsumerServiceID: consumer, ProducerServiceID: producer, InterfaceID: initial.Contracts[0].InterfaceID, OperationKey: "GET /orders/{id}",
			}))
			proposal, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
			requireOK(t, err)
			id := proposal.ChangeSet.ID
			current := func() domain.Acknowledgment {
				t.Helper()
				acks, err := st.ListAcknowledgments(ctx, id)
				requireOK(t, err)
				if len(acks) != 1 || acks[0].ID == "" {
					t.Fatalf("unexpected responses %+v", acks)
				}
				return acks[0]
			}
			respond := func(expected string, decision domain.AckResponse) error {
				_, err := c.Respond(ctx, id, coordinator.ConsumerResponse{
					ConsumerServiceID: consumer, Response: decision, Actor: "reviewer", Notes: "test", ExpectedAcknowledgmentID: &expected,
				})
				return err
			}
			stale := func(err error) bool {
				var app *domain.AppError
				return errors.As(err, &app) && app.Code == "ACKNOWLEDGMENT_STALE" && errors.Is(err, domain.ErrConflict)
			}
			requireOK(t, respond("none", domain.AckMigrating))
			first := current()
			// All requests observed the same pending migration. Even identical
			// decisions must compete for that one revision.
			const count = 8
			start := make(chan struct{})
			done := make(chan error, count)
			for range count {
				go func() { <-start; done <- respond(first.ID, domain.AckBlocked) }()
			}
			close(start)
			success := 0
			for range count {
				if err := <-done; err == nil {
					success++
				} else if !stale(err) {
					t.Errorf("race failed: %v", err)
				}
			}
			last := current()
			if success != 1 || last.ID == first.ID || last.Response != domain.AckBlocked {
				t.Fatalf("%d accepted; current %+v", success, last)
			}
			for _, expected := range []string{"none", first.ID} {
				if err := respond(expected, domain.AckApproved); !stale(err) {
					t.Fatalf("stale approval %q: %v", expected, err)
				}
			}
			// Even a return to identical content must invalidate the first ID.
			requireOK(t, respond(last.ID, domain.AckMigrating))
			if !stale(respond(first.ID, domain.AckApproved)) {
				t.Fatal("accepted old revision after returning to migrating")
			}
			history, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id, Action: "changeset.acknowledged"})
			requireOK(t, err)
			if len(history) != 3 {
				t.Fatalf("unexpected audit count %d", len(history))
			}
			versions := map[string]string{}
			for _, ev := range history {
				versions[ev.Payload["acknowledgment_id"].(string)] = ev.Payload["previous_acknowledgment_id"].(string)
			}
			next := current()
			if versions[first.ID] != "none" || versions[last.ID] != first.ID || versions[next.ID] != last.ID {
				t.Fatalf("incorrect response history: %+v", versions)
			}
			requireOK(t, respond(next.ID, domain.AckApproved))
			cs, err := st.GetChangeSet(ctx, id)
			requireOK(t, err)
			if cs.Status != domain.ChangeSetPublished {
				t.Fatal("fresh approval did not publish")
			}
		})
	}
}
