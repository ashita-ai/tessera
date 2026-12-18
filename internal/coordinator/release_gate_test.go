package coordinator_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func checkRelease(t *testing.T, c *coordinator.Coordinator, contract string, codes ...string) *coordinator.ReleaseStatus {
	t.Helper()
	status, err := c.ReleaseStatus(t.Context(), contract)
	requireOK(t, err)
	actual := []string{}
	for _, h := range status.Holds {
		actual = append(actual, h.Code)
	}
	if !slices.Equal(codes, actual) || status.Current != (len(codes) == 0) || status.ContractID != contract || status.CheckedAt.IsZero() {
		t.Fatalf("expected %v, got %+v", codes, status)
	}
	return status
}

func TestReleaseStatusAtomicInterfaces(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer := impactService(t, st)
			base, err := c.Publish(ctx, submission(producer, ordersHTTPv1, ordersHTTPv1))
			requireOK(t, err)
			public, internal := base.Contracts[0], base.Contracts[1]
			before := checkRelease(t, c, public.ID)
			if before.Receipt != *base.Receipt || before.Interfaces != 2 {
				t.Fatal(before)
			}
			next := submission(producer, ordersHTTPv1)
			next.Interfaces[0].InterfaceName = "internal"
			next.Interfaces[0].CompatibilityMode = domain.CompatFull
			updated, err := c.Publish(ctx, next)
			requireOK(t, err)
			checkRelease(t, c, updated.Contracts[0].ID)
			after := checkRelease(t, c, public.ID, "superseded")
			if _, err := c.DeploymentTransition(ctx, public.ID, coordinator.DeploymentBaselines{InitialInterfaces: []string{"public", "internal"}}); err == nil {
				t.Fatal("compared a superseded sibling")
			}
			if after.Holds[0].InterfaceID != internal.InterfaceID || after.Holds[0].ActiveContractID != updated.Contracts[0].ID {
				t.Fatal(after)
			}
			history, err := c.GetReceipt(ctx, store.ReleaseLookup{ContractID: public.ID})
			requireOK(t, err)
			requireOK(t, history.Verify(coordinator.ReleasePolicy{SHA256: base.Receipt.SHA256, ContractID: public.ID}))
		})
	}
}

func TestDeploymentBaselinesMixedInterfaces(t *testing.T) {
	d := coordinator.ReleaseDocument{Interfaces: []coordinator.ReleaseInterface{
		{Name: "public", BaselineContractID: "old", BaselineVersion: "1.0.0"}, {Name: "events"},
	}}
	valid := coordinator.DeploymentBaselines{ContractIDs: []string{"old"}, InitialInterfaces: []string{"events"}}
	requireOK(t, d.CheckBaselines(valid))
	for _, b := range []coordinator.DeploymentBaselines{
		{}, {ContractIDs: []string{"old"}}, {InitialInterfaces: []string{"events"}},
		{InitialInterfaces: []string{"events", "events"}},
		{InitialInterfaces: []string{"public", "events"}},
		{ContractIDs: []string{"old"}, InitialInterfaces: []string{"public"}},
		{ContractIDs: []string{"old"}, InitialInterfaces: []string{""}},
	} {
		if d.CheckBaselines(b) == nil {
			t.Fatalf("accepted mismatched baselines %+v", b)
		}
	}
	d.Evidence.UnreadableBaselines = []string{"public"}
	if d.CheckBaselines(valid) == nil {
		t.Fatal("unreadable baseline accepted")
	}
}

func TestReleaseStatusRequiresExactDeploymentStep(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer, billing := impactService(t, st), impactService(t, st)
			base, err := c.Publish(ctx, submission(producer, ordersHTTPv1, ordersHTTPv1))
			requireOK(t, err)
			pub, internal := base.Contracts[0], base.Contracts[1]
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
				ProducerServiceID: producer, ConsumerServiceID: billing, InterfaceID: pub.InterfaceID,
				OperationKey: "GET /orders/{id}", Source: domain.SourceDeclared, UsedFields: []string{"currency"},
			}))
			change, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
			requireOK(t, err)
			_, published, err := c.Acknowledge(ctx, change.ChangeSet.ID, billing, domain.AckApproved, "test", "", nil)
			requireOK(t, err)
			step := published[0].ID
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
				ProducerServiceID: producer, ConsumerServiceID: impactService(t, st), InterfaceID: pub.InterfaceID,
				OperationKey: "GET /orders/{id}", Source: domain.SourceDeclared, UsedFields: []string{"currency"},
			}))
			checkRelease(t, c, step, "new_consumer")

			// Both subsequent edits are compatible relative to the registry.
			// Production still runs the old public version with currency.
			next, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency+"\nx-build: 3\n", ordersHTTPv1+"\nx-build: 3\n"))
			requireOK(t, err)
			id := next.Contracts[0].ID
			checkRelease(t, c, id)
			r, err := c.GetReceipt(ctx, store.ReleaseLookup{ContractID: id})
			requireOK(t, err)
			// A read-only comparison names both consumers of the public
			// field even though neither blocks the final registry step.
			jump := coordinator.DeploymentBaselines{ContractIDs: []string{internal.ID, pub.ID}}
			direct, err := c.DeploymentTransition(ctx, id, jump)
			requireOK(t, err)
			if direct.BaselinesMatch || direct.Receipt != r.ReceiptRef || direct.Breaking != 1 || direct.Blocking != 2 || len(direct.Consumers) != 2 ||
				len(direct.Findings) == 0 || direct.Findings[0].Field != "currency" || len(direct.Interfaces) != 2 || direct.Interfaces[0].From != pub.ID ||
				direct.Interfaces[0].ReviewedFrom != step || !direct.Interfaces[0].Breaking || direct.Interfaces[1].Breaking {
				t.Fatalf("wrong direct comparison %+v", direct)
			}
			for _, row := range direct.Evidence.Rows {
				if row.InterfaceID != pub.InterfaceID || row.Operation != "GET /orders/{id}" {
					t.Fatal(row)
				}
			}
			last, err := c.DeploymentTransition(ctx, id, coordinator.DeploymentBaselines{ContractIDs: []string{internal.ID, step}})
			requireOK(t, err)
			if !last.BaselinesMatch || last.Breaking != 0 || last.Blocking != 0 {
				t.Fatal(last)
			}
			for _, pins := range []coordinator.DeploymentBaselines{
				{}, {ContractIDs: []string{step}}, {ContractIDs: []string{pub.ID, step}}, {ContractIDs: []string{step, "wrong"}},
				{ContractIDs: []string{step}, InitialInterfaces: []string{"public"}}, {InitialInterfaces: []string{"internal", "internal"}},
			} {
				if _, err := c.DeploymentTransition(ctx, id, pins); err == nil {
					t.Fatalf("accepted %+v", pins)
				}
			}
			for _, tc := range []struct {
				from []string
				ok   bool
			}{
				{[]string{pub.ID, internal.ID}, false},
				{[]string{step}, false},
				{[]string{step, step}, false},
				{[]string{internal.ID, ""}, false},
				{[]string{internal.ID, step}, true},
			} {
				baseline := coordinator.DeploymentBaselines{ContractIDs: tc.from}
				live, err := c.ReleaseStatusFrom(ctx, id, baseline)
				if (err == nil && live.Current) != tc.ok {
					t.Fatalf("live from %v: %+v %v", tc.from, live, err)
				}
				err = r.Verify(coordinator.ReleasePolicy{SHA256: r.SHA256, ContractID: id, Deployment: baseline})
				if (err == nil) != tc.ok {
					t.Fatalf("offline from %v: %v", tc.from, err)
				}
			}
		})
	}
}

func TestReleaseStatusReplaysOriginalProjection(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer, billing, analytics := impactService(t, st), impactService(t, st), impactService(t, st)
			base, err := c.Publish(ctx, submission(producer, ordersHTTPv1, ordersHTTPv1))
			requireOK(t, err)
			const op = "GET /orders/{id}"
			declare := func(consumer string, index int, field string) *domain.ServiceDependency {
				t.Helper()
				d := &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: consumer, InterfaceID: base.Contracts[index].InterfaceID, OperationKey: op, Source: domain.SourceDeclared, UsedFields: []string{field}}
				requireOK(t, st.UpsertDependency(ctx, d))
				return d
			}
			dep := declare(billing, 0, "currency")
			update, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
			requireOK(t, err)
			_, published, err := c.Acknowledge(ctx, update.ChangeSet.ID, billing, domain.AckApproved, "test", "", nil)
			requireOK(t, err)
			id := published[0].ID
			checkRelease(t, c, id)
			// Extra traffic and a sibling with the same route do not change the work.
			declare(analytics, 1, "currency")
			declare(analytics, 0, "id")
			requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: producer, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/777", CallCount: 313}))
			status := checkRelease(t, c, id)
			if !status.HasObservedTraffic || status.Required != 1 {
				t.Fatal(status)
			}
			declare(analytics, 0, "currency")
			status = checkRelease(t, c, id, "new_consumer")
			if h := status.Holds[0]; h.ConsumerID != analytics || h.Operation != op || h.Field != "currency" || h.Source != "declared" {
				t.Fatal(status)
			}
			declare(analytics, 0, "id")
			checkRelease(t, c, id)
			_, err = st.SetReleaseCondition(ctx, dep.ID, dep.UpdatedAt, &domain.ReleaseCondition{ID: "recheck", Trigger: domain.ReviewOperation})
			requireOK(t, err)
			status = checkRelease(t, c, id, "conditions_changed")
			if status.Holds[0].ConsumerID != billing || status.Holds[0].ConditionID != "recheck" {
				t.Fatal(status)
			}
		})
	}
}

type afterReceiptRead struct {
	store.Store
	publish func() error
}

func (s afterReceiptRead) WithSnapshot(ctx context.Context, fn func(store.Store) error) error {
	return s.Store.WithSnapshot(ctx, func(snapshot store.Store) error {
		return fn(afterReceiptRead{snapshot, s.publish})
	})
}

func (s afterReceiptRead) GetRelease(ctx context.Context, q store.ReleaseLookup) (*store.ReleaseRecord, error) {
	r, err := s.Store.GetRelease(ctx, q)
	if err == nil {
		err = s.publish()
	}
	return r, err
}

func TestReleaseStatusSnapshotAcrossAnotherPublication(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			reader, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer reader.Close()
			writer, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer writer.Close()
			reg := engine.NewRegistry(openapi.New())
			c := coordinator.New(writer, reg, nil, false)
			producer := impactService(t, writer)
			version, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			id := version.Contracts[0].ID
			overlap := coordinator.New(afterReceiptRead{reader, func() error {
				_, err := c.Publish(ctx, submission(producer, ordersHTTPv1+"\nx-release: second\n"))
				return err
			}}, reg, nil, false)
			status, err := overlap.ReleaseStatus(ctx, id)
			requireOK(t, err)
			if !status.Current {
				t.Fatalf("mixed revisions in a single snapshot: %+v", status)
			}
			checkRelease(t, c, id, "superseded")
		})
	}
}

func TestReleaseStatusDetectsAnonymousTrafficAfterRemoval(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, true)
			producer, client := impactService(t, st), impactService(t, st)
			const control = "  /health:\n    get:\n      responses:\n        '200': {description: OK}\n"
			_, err = c.Publish(ctx, submission(producer, ordersHTTPv1+control))
			requireOK(t, err)
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: client, OperationKey: "GET /health", Source: domain.SourceDeclared}))
			update, err := c.Publish(ctx, submission(producer, "openapi: 3.0.3\ninfo: {title: Orders, version: '2'}\npaths:\n"+control))
			requireOK(t, err)
			id := update.Contracts[0].ID
			checkRelease(t, c, id)
			observe := func(key string) {
				requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: producer, Protocol: domain.ProtocolOpenAPI, OperationKey: key, CallCount: 1}))
			}
			observe("GET /health")
			checkRelease(t, c, id)
			observe("GET /orders/sensitive-id")
			status := checkRelease(t, c, id, "unidentified_callers")
			if status.Holds[0].Operation != "GET /orders/{id}" {
				t.Fatal(status)
			}
		})
	}
}

func TestReleaseAddedOperationCallers(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, true)
			producer, oldReader, lateReader := impactService(t, st), impactService(t, st), impactService(t, st)
			const addition = "  /summary/{id}:\n    get:\n      responses:\n        '200': {description: OK}\n"
			const op = "GET /summary/{id}"
			base, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			iface := base.Contracts[0].InterfaceID
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: oldReader, OperationKey: "GET /summary/private-1", Source: domain.SourceOTLP, CallCount: 2, LinkedServerSpans: 2}))
			observe := func(id string) {
				requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: producer, Protocol: domain.ProtocolOpenAPI, OperationKey: id, CallCount: 2}))
			}
			observe("GET /summary/private-1")
			pub, err := c.Publish(ctx, submission(producer, ordersHTTPv1+addition))
			requireOK(t, err)
			id := pub.Contracts[0].ID
			first := checkRelease(t, c, id).CallerChanges
			if !first.Stable() || first.ReviewedLinks != 1 || first.CurrentLinks != 1 || first.ObservedOperations != 1 {
				t.Fatalf("existing client on new operation: %+v", first)
			}
			observe("GET /orders/untouched")
			observe("GET /unrelated")
			if !checkRelease(t, c, id).CallerChanges.Stable() {
				t.Fatal("control changed")
			}
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: lateReader, InterfaceID: iface, OperationKey: op, Source: domain.SourceDeclared}))
			observe("GET /summary/private-2")
			result := checkRelease(t, c, id).CallerChanges
			if result.Stable() || result.NewLinks != 1 || result.CurrentLinks != 2 || result.IncreasedUnconfirmed != 1 || len(result.Changes) != 2 {
				t.Fatal(result)
			}
			for _, v := range result.Changes {
				if v.Operation != op || v.InterfaceID != iface || v.Kind == "new_link" && v.ConsumerID != lateReader {
					t.Fatal(v)
				}
			}
			from := coordinator.DeploymentBaselines{ContractIDs: []string{base.Contracts[0].ID}}
			now, err := c.DeploymentCallers(ctx, id, from)
			requireOK(t, err)
			if !slices.Equal(now.Summary.Changes, result.Changes) {
				t.Fatal(now)
			}
		})
	}
}
