package coordinator_test

import (
	"encoding/json"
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

func readAction(t *testing.T, c *coordinator.Coordinator, id, kind, attention, serviceID string, other int) coordinator.ReviewAction {
	t.Helper()
	review, err := c.GetReview(t.Context(), id)
	requireOK(t, err)
	a := review.NextAction
	if a.Path != "/changesets/"+id || a.Kind != kind || a.Attention != attention || a.ServiceID != serviceID || a.OtherOutstandingConsumers != other {
		t.Fatalf("expected %s/%s for %q and %d other consumers, got %+v", kind, attention, serviceID, other, a)
	}
	if kind == "closed" {
		if a.Question != "" || a.Verification != "" || a.Step != nil || a.OwnerTeamID != "" || a.OwnerTeamName != "" {
			t.Fatalf("closed review requested work: %+v", a)
		}
	} else if a.ServiceName == "" || !strings.HasSuffix(a.Question, "?") || a.Verification == "" {
		t.Fatalf("incomplete action: %+v", a)
	}
	return a
}

func TestReviewActionFollowsConsumerResponses(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			team := domain.Team{Name: uuid.NewString()}
			requireOK(t, st.CreateTeam(ctx, &team))
			producer := domain.Service{Name: uuid.NewString()}
			consumer := domain.Service{Name: uuid.NewString(), OwnerTeamID: team.ID}
			requireOK(t, st.CreateService(ctx, &producer))
			requireOK(t, st.CreateService(ctx, &consumer))
			wildcard, other := impactService(t, st), impactService(t, st)
			_, err = c.Publish(ctx, submission(producer.ID, ordersHTTPv1))
			requireOK(t, err)
			const op = "GET /orders/{id}"
			for _, d := range []domain.ServiceDependency{
				{ConsumerServiceID: consumer.ID, OperationKey: op, Source: domain.SourceOTLP, CallCount: 12},
				{ConsumerServiceID: consumer.ID, OperationKey: op, Source: domain.SourceStatic, CallSite: "client.go:8"},
				{ConsumerServiceID: other, OperationKey: op, Source: domain.SourceDeclared},
				{ConsumerServiceID: wildcard, OperationKey: "*", Source: domain.SourceStatic},
			} {
				d.ProducerServiceID = producer.ID
				requireOK(t, st.UpsertDependency(ctx, &d))
			}
			proposal, err := c.Publish(ctx, submission(producer.ID, ordersHTTPv2BreakCurrency))
			requireOK(t, err)
			id := proposal.ChangeSet.ID
			ack := func(service string, response domain.AckResponse) {
				t.Helper()
				_, _, err := c.Acknowledge(ctx, id, service, response, "reviewer", "private note", nil)
				requireOK(t, err)
			}
			a := readAction(t, c, id, "verify_usage", "mechanical", wildcard, 2)
			if a.Step == nil || !a.Step.NeedsUsageCheck || a.OwnerTeamID != "" || a.OwnerTeamName != "" || !strings.Contains(a.Question, op) {
				t.Fatalf("unconfirmed usage: %+v", a)
			}
			ack(wildcard, domain.AckApproved)
			// A moved call site does not change impact, but the guidance
			// should use its current location without rewriting the proposal.
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
				ConsumerServiceID: consumer.ID, ProducerServiceID: producer.ID, OperationKey: op,
				Source: domain.SourceStatic, CallSite: "moved.go:21",
			}))
			a = readAction(t, c, id, "consumer_review", "owner_judgment", consumer.ID, 1)
			if a.OwnerTeamID != team.ID || a.OwnerTeamName != team.Name || a.Step == nil || a.Step.FieldPath != "currency" || !strings.Contains(a.Question, "currency") || !strings.Contains(a.Verification, "moved.go:21") || !strings.Contains(a.Verification, a.Step.Action) {
				t.Fatalf("lost current owner or concrete verification: %+v", a)
			}
			stored, err := st.GetChangeSet(ctx, id)
			requireOK(t, err)
			if stored.AffectedServices[0].MigrationSteps[0].CallSite != "client.go:8" {
				t.Fatal("read changed the original migration plan")
			}
			ack(other, domain.AckMigrating)
			readAction(t, c, id, "verify_migration", "mechanical", other, 1)
			ack(consumer.ID, domain.AckBlocked)
			// The submitting team is historical. Route a blocker to the
			// producer's current owner without leaking the response notes.
			producer.OwnerTeamID = team.ID
			requireOK(t, st.UpdateService(ctx, &producer))
			a = readAction(t, c, id, "resolve_block", "owner_judgment", producer.ID, 1)
			payload, err := json.Marshal(a)
			requireOK(t, err)
			if a.OwnerTeamID != team.ID || !strings.Contains(a.Question, consumer.Name) || strings.Contains(string(payload), "private note") {
				t.Fatalf("wrong blocker routing: %s", payload)
			}
			ack(consumer.ID, domain.AckApproved)
			readAction(t, c, id, "verify_migration", "mechanical", other, 0)
			ack(other, domain.AckApproved)
			readAction(t, c, id, "closed", "none", "", 0)
		})
	}
}

func TestReviewActionPrioritizesConflictsAndCoverage(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
	producer, legacy, reader := impactService(t, st), impactService(t, st), impactService(t, st)
	const original = ordersHTTPv1 + "  /legacy:\n    get:\n      responses:\n        \"200\": {description: OK}\n"
	_, err = c.Publish(ctx, submission(producer, original))
	requireOK(t, err)
	requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: legacy, ProducerServiceID: producer, OperationKey: "GET /legacy"}))
	requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: producer, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/42", CallCount: 1}))
	proposal, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
	requireOK(t, err)
	id := proposal.ChangeSet.ID
	a := readAction(t, c, id, "trace_callers", "mechanical", producer, 1)
	if !strings.Contains(a.Question, "GET /orders/{id}") || a.Step != nil {
		t.Fatalf("missing gap: %+v", a)
	}
	_, _, err = c.Acknowledge(ctx, id, legacy, domain.AckApproved, "reviewer", "", nil)
	requireOK(t, err)
	readAction(t, c, id, "trace_callers", "mechanical", producer, 0)
	// The only known blocker has already approved. Closing the anonymous
	// traffic gap does not publish the proposal or solicit a second vote.
	dep := domain.ServiceDependency{ConsumerServiceID: reader, ProducerServiceID: producer, OperationKey: "GET /orders/{id}", UsedFields: []string{"id"}}
	requireOK(t, st.UpsertDependency(ctx, &dep))
	readAction(t, c, id, "producer_review", "owner_judgment", producer, 0)
	events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id})
	requireOK(t, err)
	if len(events) != 2 {
		t.Fatalf("a read mutated review history: %+v", events)
	}
	// A stale relationship is still potentially affected but cannot cover
	// the traffic. The changed reviewer set takes precedence over the gap.
	dep.UsedFields = []string{"currency"}
	dep.Status = domain.DepStale
	requireOK(t, st.UpsertDependency(ctx, &dep))
	r, err := c.GetReview(ctx, id)
	requireOK(t, err)
	if len(r.CoverageGaps) == 0 || r.Conflict == nil || r.Conflict.Code != "CHANGESET_IMPACT_CHANGED" {
		t.Fatalf("expected both changed impact and a gap: %+v", r)
	}
	readAction(t, c, id, "refresh", "mechanical", producer, 0)
	compatible := strings.Replace(original, "amount:\n", "reference: {type: string}\n                  amount:\n", 1)
	_, err = c.Publish(ctx, submission(producer, compatible))
	requireOK(t, err)
	readAction(t, c, id, "rebase", "mechanical", producer, 0)
	_, err = c.WithdrawChangeSet(ctx, id, "reviewer")
	requireOK(t, err)
	readAction(t, c, id, "closed", "none", "", 0)
}

func TestReviewActionNoKnownCallersAndInvalidDraft(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
	producer := impactService(t, st)
	_, err = c.Publish(ctx, submission(producer, ordersHTTPv1))
	requireOK(t, err)
	proposal, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
	requireOK(t, err)
	cs := proposal.ChangeSet
	readAction(t, c, cs.ID, "trace_callers", "mechanical", producer, 0)
	cs.Changes[0].RawSpec = "not a contract"
	requireOK(t, st.UpdateChangeSet(ctx, cs))
	readAction(t, c, cs.ID, "correct", "mechanical", producer, 0)
}
