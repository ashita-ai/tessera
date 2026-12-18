package coordinator_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func requireStaleCheck(t *testing.T, err error) {
	t.Helper()
	var conflict *domain.AppError
	if !errors.Is(err, domain.ErrConflict) || !errors.As(err, &conflict) || conflict.Code != "CHECK_STALE" {
		t.Fatalf("expected CHECK_STALE, got %v", err)
	}
}

func TestCheckedPublicationBindsInputAndIntent(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	for _, name := range []string{"one", "two"} {
		requireOK(t, st.CreateService(ctx, &domain.Service{ID: name, Name: name}))
	}
	c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
	input := submission("one", ordersHTTPv1)
	result, err := c.Check(ctx, input)
	requireOK(t, err)
	if result.CheckToken == "" || result.Changes[0].RawSpec != ordersHTTPv1 {
		t.Fatalf("missing token or mutated result: %+v", result)
	}
	input.CheckToken = result.CheckToken
	for _, tc := range []struct {
		name   string
		change func(*coordinator.PublishInput)
	}{
		{"producer", func(in *coordinator.PublishInput) { in.ServiceID = "two" }},
		{"raw content", func(in *coordinator.PublishInput) { in.Interfaces[0].RawSpec += "\n" }},
		{"interface", func(in *coordinator.PublishInput) { in.Interfaces[0].InterfaceName = "different" }},
		{"version override", func(in *coordinator.PublishInput) { in.Interfaces[0].Version = "1.0.0" }},
		{"mode override", func(in *coordinator.PublishInput) { in.Interfaces[0].CompatibilityMode = domain.CompatBackward }},
		{"preserve guarantees", func(in *coordinator.PublishInput) { in.Interfaces[0].PreserveGuarantees = true }},
		{"guarantees", func(in *coordinator.PublishInput) {
			in.Interfaces[0].Guarantees = &domain.ServiceGuarantees{AuthScheme: "token"}
		}},
		{"force", func(in *coordinator.PublishInput) { in.Force = true; in.ForceReason = "urgent" }},
		{"unknown token", func(in *coordinator.PublishInput) { in.CheckToken = "unrelated" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			altered := input
			altered.Interfaces = []coordinator.InterfaceSubmission{input.Interfaces[0]}
			tc.change(&altered)
			_, err := c.Publish(ctx, altered)
			requireStaleCheck(t, err)
		})
	}
	audit, err := st.ListAuditEvents(ctx, store.AuditFilter{})
	requireOK(t, err)
	if len(audit) != 0 {
		t.Fatal("stale checks wrote audit events")
	}
	input.Title, input.Actor, input.SourceRef = "Initial", "owner", "revision"
	published, err := c.Publish(ctx, input)
	requireOK(t, err)
	if published.Action != "published" {
		t.Fatal(published.Action)
	}
	_, err = c.Publish(ctx, input)
	requireStaleCheck(t, err)
	input.CheckToken = ""
	legacy, err := c.Publish(ctx, input)
	requireOK(t, err)
	if legacy.Action != "no_change" {
		t.Fatal(legacy.Action)
	}
}

func TestCheckedPublicationRevalidatesConsumerImpact(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, true)
	for _, name := range []string{"producer", "first", "second"} {
		requireOK(t, st.CreateService(ctx, &domain.Service{ID: name, Name: name}))
	}
	_, err = c.Publish(ctx, submission("producer", ordersHTTPv1))
	requireOK(t, err)
	input := submission("producer", ordersHTTPv2BreakCurrency)
	preview := func() *coordinator.CheckResult {
		r, err := c.Check(ctx, input)
		requireOK(t, err)
		return r
	}
	usage := func(consumer string, count int64) {
		requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
			ProducerServiceID: "producer", ConsumerServiceID: consumer, OperationKey: "GET /orders/{id}",
			Source: domain.SourceDeclared, UsedFields: []string{"currency"},
			// Legacy metadata must not contribute to the live count.
			CallCount: 1000,
		}))
		if count > 0 {
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
				ProducerServiceID: "producer", ConsumerServiceID: consumer, OperationKey: "GET /orders/{id}", Source: domain.SourceOTLP, CallCount: count,
			}))
		}
	}
	first := preview()
	if !first.SafeToShip {
		t.Fatal(first.Summary)
	}
	input.CheckToken = first.CheckToken
	usage("first", 10)
	_, err = c.Publish(ctx, input)
	requireStaleCheck(t, err)
	withOne := preview()
	if !withOne.RequiresProposal {
		t.Fatal(withOne.Summary)
	}
	input.CheckToken = withOne.CheckToken
	// A request to create a review must not silently publish the draft
	// when a consumer updates its projection between the two calls.
	requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
		ProducerServiceID: "producer", ConsumerServiceID: "first", OperationKey: "GET /orders/{id}",
		UsedFields: []string{"id"},
	}))
	if !preview().SafeToShip {
		t.Fatal("updated projection should permit direct publication")
	}
	_, err = c.Publish(ctx, input)
	requireStaleCheck(t, err)
	usage("first", 0)
	usage("second", 1)
	_, err = c.Publish(ctx, input)
	requireStaleCheck(t, err)
	pending, err := st.ListChangeSets(ctx, store.ChangeSetFilter{ServiceID: "producer"})
	requireOK(t, err)
	if len(pending) != 0 {
		t.Fatal("stale check created a proposal")
	}
	withBoth := preview()
	if len(withBoth.AffectedServices) != 2 || withBoth.AffectedServices[0].ObservedCalls != 10 {
		t.Fatalf("lost call counts in preview: %+v", withBoth.AffectedServices)
	}
	input.CheckToken = withBoth.CheckToken
	usage("second", 30)
	latest := preview()
	if latest.AffectedServices[0].ServiceID != "second" || latest.CheckToken != input.CheckToken {
		t.Fatal("live call counts or display order invalidated the check")
	}
	result, err := c.Publish(ctx, input)
	requireOK(t, err)
	if result.Action != "proposal_created" || len(result.ChangeSet.AffectedServices) != 2 {
		t.Fatal(result)
	}
}

func TestConcurrentCheckedPublication(t *testing.T) {
	for name, url := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			// Separate pools exercise the database lock across server replicas.
			st, err := sqlstore.Open(ctx, url)
			requireOK(t, err)
			defer st.Close()
			other, err := sqlstore.Open(ctx, url)
			requireOK(t, err)
			defer other.Close()
			svc := &domain.Service{Name: uuid.NewString()}
			requireOK(t, st.CreateService(ctx, svc))
			reg := engine.NewRegistry(openapi.New())
			first := coordinator.New(st, reg, nil, false)
			second := coordinator.New(other, reg, nil, false)
			initial, err := first.Publish(ctx, submission(svc.ID, ordersHTTPv1))
			requireOK(t, err)
			start := make(chan struct{})
			finished := make(chan error, 2)
			for _, name := range []string{"A", "B"} {
				edit := submission(svc.ID, strings.Replace(ordersHTTPv1, "Orders HTTP", "Orders "+name, 1))
				preview, err := first.Check(ctx, edit)
				requireOK(t, err)
				edit.CheckToken = preview.CheckToken
				server := first
				if name == "B" {
					server = second
				}
				go func() {
					<-start
					_, err := server.Publish(ctx, edit)
					finished <- err
				}()
			}
			close(start)
			a, b := <-finished, <-finished
			if a != nil {
				a, b = b, a
			}
			requireOK(t, a)
			requireStaleCheck(t, b)
			contracts, err := st.ListContractsByInterface(ctx, initial.Contracts[0].InterfaceID)
			requireOK(t, err)
			audits, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: svc.ID})
			requireOK(t, err)
			if len(contracts) != 2 || len(audits) != 2 {
				t.Fatalf("contracts=%d audit=%d", len(contracts), len(audits))
			}
		})
	}
}
