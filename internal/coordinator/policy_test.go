package coordinator_test

import (
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestPublishedCompatibilityIsInherited(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		databases["postgres"] = raw
	}
	for name, dsn := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer := &domain.Service{Name: uuid.NewString()}
			consumer := &domain.Service{Name: uuid.NewString()}
			requireOK(t, st.CreateService(ctx, producer))
			requireOK(t, st.CreateService(ctx, consumer))
			initial, err := c.Publish(ctx, submission(producer.ID, ordersHTTPv1))
			requireOK(t, err)
			iface := initial.Contracts[0].InterfaceID
			checkMode := func(mode domain.CompatibilityMode) {
				t.Helper()
				got, err := st.GetInterface(ctx, iface)
				requireOK(t, err)
				if got.CompatibilityMode != mode {
					t.Fatalf("got %s, want %s", got.CompatibilityMode, mode)
				}
			}
			strict := submission(producer.ID, ordersHTTPv1)
			strict.Interfaces[0].CompatibilityMode = domain.CompatFull
			preview, err := c.Check(ctx, strict)
			requireOK(t, err)
			checkMode(domain.CompatBackward)
			changes := preview.Changes[0].Diff.Changes
			if len(changes) != 1 || changes[0].Code != "COMPATIBILITY_MODE_CHANGED" || changes[0].OldValue != "backward" || changes[0].NewValue != "full" {
				t.Fatal(changes)
			}
			strict.CheckToken = preview.CheckToken
			pub, err := c.Publish(ctx, strict)
			requireOK(t, err)
			if len(pub.Contracts) != 1 || pub.Contracts[0].Version != "1.0.1" {
				t.Fatalf("expected patch revision: %+v", pub)
			}
			checkMode(domain.CompatFull)
			same, err := c.Publish(ctx, submission(producer.ID, ordersHTTPv1))
			requireOK(t, err)
			if same.Action != "no_change" {
				t.Fatal(same)
			}
			audits, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: producer.ID})
			requireOK(t, err)
			if len(audits) != 2 || audits[0].Payload["compatibility_modes"].(map[string]any)["public"] != "full" {
				t.Fatal(audits)
			}
			addition := ordersHTTPv1 + "  /new:\n    get:\n      responses:\n        '200': {description: OK}\n"
			report, err := c.Check(ctx, submission(producer.ID, addition))
			requireOK(t, err)
			if !report.Changes[0].Diff.IsBreaking || report.SafeToShip {
				t.Fatal("lost full compatibility on implicit check")
			}
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: consumer.ID, ProducerServiceID: producer.ID, OperationKey: "GET /orders/{id}"}))
			relax := submission(producer.ID, ordersHTTPv2BreakCurrency)
			relax.Interfaces[0].CompatibilityMode = domain.CompatBackward
			pending, err := c.Publish(ctx, relax)
			requireOK(t, err)
			if pending.ChangeSet == nil {
				t.Fatal("missing consumer review")
			}
			checkMode(domain.CompatFull)
			_, published, err := c.Acknowledge(ctx, pending.ChangeSet.ID, consumer.ID, domain.AckApproved, "reviewer", "updated client", nil)
			requireOK(t, err)
			if len(published) != 1 {
				t.Fatal(published)
			}
			checkMode(domain.CompatBackward)
		})
	}
}
