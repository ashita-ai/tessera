package coordinator_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

// Reproduce the original v2 persisted shape: every manifest entry was
// included, compatibility modes and consumer migration steps were absent.
func legacyMixedReview(t *testing.T) (*sqlstore.SQLStore, *coordinator.Coordinator, *domain.ChangeSet) {
	t.Helper()
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	t.Cleanup(func() { st.Close() })
	for _, id := range []string{"producer", "caller", "late"} {
		requireOK(t, st.CreateService(ctx, &domain.Service{ID: id, Name: id}))
	}
	c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
	initial, err := c.Publish(ctx, submission("producer", ordersHTTPv1, ordersHTTPv1))
	requireOK(t, err)
	requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
		ConsumerServiceID: "caller", ProducerServiceID: "producer", InterfaceID: initial.Contracts[0].InterfaceID, OperationKey: "GET /orders/{id}",
	}))
	change, err := c.Check(ctx, submission("producer", ordersHTTPv2BreakCurrency, ordersHTTPv1))
	requireOK(t, err)
	for i := range change.Changes {
		change.Changes[i].CompatibilityMode = ""
	}
	for i := range change.AffectedServices {
		change.AffectedServices[i].MigrationSteps = nil
	}
	cs := &domain.ChangeSet{ServiceID: "producer", Title: "Upgrade", ChangeType: change.ChangeType,
		Changes: change.Changes, AffectedServices: change.AffectedServices}
	requireOK(t, st.CreateChangeSet(ctx, cs))
	requireOK(t, st.AppendAuditEvent(ctx, &domain.AuditEvent{EntityID: cs.ID, EntityType: "changeset", Action: "changeset.created"}))
	return st, c, cs
}

func TestResolveLegacyMixedReview(t *testing.T) {
	for _, decision := range []string{"approve", "force", "refresh"} {
		t.Run(decision, func(t *testing.T) {
			ctx := t.Context()
			st, c, old := legacyMixedReview(t)
			before, err := st.GetActiveContract(ctx, old.Changes[1].InterfaceID)
			requireOK(t, err)
			preview, err := c.GetReview(ctx, old.ID)
			requireOK(t, err)
			if preview.Conflict != nil || len(preview.ChangeSet.Changes) != 1 || preview.ChangeSet.Changes[0].InterfaceName != "public" {
				t.Fatalf("incorrect pending preview: %+v", preview)
			}
			pending, contracts, err := c.Acknowledge(ctx, old.ID, "caller", domain.AckMigrating, "reader", "testing", nil)
			requireOK(t, err)
			if pending.Status != domain.ChangeSetPending || len(pending.Changes) != 1 || len(contracts) != 0 {
				t.Fatal("a migration response should keep only the actual update pending")
			}
			id := old.ID
			if decision == "refresh" {
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
					ConsumerServiceID: "late", ProducerServiceID: "producer", InterfaceID: old.Changes[0].InterfaceID, OperationKey: "GET /orders/{id}",
				}))
				next, err := c.RefreshChangeSet(ctx, id, "producer")
				requireOK(t, err)
				if next.ID == id || len(next.Changes) != 1 || len(next.AffectedServices) != 2 {
					t.Fatalf("refreshed review: %+v", next)
				}
				id = next.ID
				_, published, err := c.Acknowledge(ctx, id, "late", domain.AckApproved, "late", "", nil)
				requireOK(t, err)
				if len(published) != 0 {
					t.Fatal("published before both callers approved")
				}
			}
			var resolved *domain.ChangeSet
			action := "changeset.published"
			if decision == "force" {
				action = "changeset.force_published"
				resolved, contracts, err = c.ForcePublishChangeSet(ctx, id, "admin", "verified manually")
			} else {
				resolved, contracts, err = c.Acknowledge(ctx, id, "caller", domain.AckApproved, "reader", "", nil)
			}
			requireOK(t, err)
			if resolved.Status != domain.ChangeSetPublished || len(contracts) != 1 || contracts[0].InterfaceID != old.Changes[0].InterfaceID {
				t.Fatalf("published contracts: %+v", contracts)
			}
			after, err := st.GetActiveContract(ctx, before.InterfaceID)
			requireOK(t, err)
			if before.ID != after.ID {
				t.Fatalf("republished unchanged sibling: %+v", after)
			}
			history, err := c.GetReview(ctx, old.ID)
			requireOK(t, err)
			if len(history.ChangeSet.Changes) != 2 || len(history.Acknowledgments) != 1 {
				t.Fatal("lost historical proposal or decision")
			}
			audit, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id, Action: action})
			requireOK(t, err)
			if len(audit) != 1 || audit[0].Payload["contracts"] != float64(1) || decision == "force" && audit[0].Payload["reason"] != "verified manually" {
				t.Fatalf("wrong publication audit: %+v", audit)
			}
		})
	}
}

func TestLegacyReviewStillGuardsEveryBaseline(t *testing.T) {
	ctx := t.Context()
	st, c, old := legacyMixedReview(t)
	edit := submission("producer", strings.Replace(ordersHTTPv1, "Orders HTTP", "New description", 1))
	edit.Interfaces[0].InterfaceName = "internal"
	_, err := c.Publish(ctx, edit)
	requireOK(t, err)
	review, err := c.GetReview(ctx, old.ID)
	requireOK(t, err)
	if review.Conflict == nil || review.Conflict.Code != "CHANGESET_STALE" || !strings.Contains(review.Conflict.Message, "internal") {
		t.Fatalf("lost baseline conflict: %+v", review.Conflict)
	}
	_, _, approveErr := c.Acknowledge(ctx, old.ID, "caller", domain.AckApproved, "reader", "", nil)
	_, _, forceErr := c.ForcePublishChangeSet(ctx, old.ID, "admin", "urgent")
	_, refreshErr := c.RefreshChangeSet(ctx, old.ID, "producer")
	for _, err := range []error{approveErr, forceErr, refreshErr} {
		var conflict *domain.AppError
		if !errors.As(err, &conflict) || conflict.Code != "CHANGESET_STALE" {
			t.Fatalf("stale review: %v", err)
		}
	}
	events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: old.ID})
	requireOK(t, err)
	if len(events) != 1 || events[0].Action != "changeset.created" {
		t.Fatalf("stale decision recorded: %+v", events)
	}
}

func TestLegacyEmptyDiffDoesNotHideChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*domain.InterfaceChange)
	}{
		{"source edit", func(ch *domain.InterfaceChange) { ch.RawSpec += "\n# new documentation" }},
		{"guarantee edit", func(ch *domain.InterfaceChange) { ch.Guarantees = &domain.ServiceGuarantees{AuthScheme: "token"} }},
		{"version override", func(ch *domain.InterfaceChange) { ch.ProposedVersion = "1.0.1" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, c, old := legacyMixedReview(t)
			tc.edit(&old.Changes[1])
			requireOK(t, st.UpdateChangeSet(ctx, old))
			review, err := c.GetReview(ctx, old.ID)
			requireOK(t, err)
			if len(review.ChangeSet.Changes) != 2 {
				t.Fatal("hid a real edit with an empty legacy diff")
			}
			_, contracts, err := c.Acknowledge(ctx, old.ID, "caller", domain.AckApproved, "reader", "", nil)
			if old.Changes[1].ProposedVersion == "1.0.1" {
				requireOK(t, err)
				if len(contracts) != 2 {
					t.Fatal("dropped requested version")
				}
			} else if !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("expected atomic conflict on changed same-version entry, got %v", err)
			}
		})
	}
}
