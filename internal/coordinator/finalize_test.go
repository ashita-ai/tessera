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

func TestProducerFinalization(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			reg := engine.NewRegistry(openapi.New())
			c := coordinator.New(st, reg, nil, false)
			producer, buyer, export, control := impactService(t, st), impactService(t, st), impactService(t, st), impactService(t, st)
			base, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			for _, svc := range []string{buyer, export, control} {
				used := "currency"
				if svc == control {
					used = "amount"
				}
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: svc, ProducerServiceID: producer,
					Source: domain.SourceDeclared, InterfaceID: base.Contracts[0].InterfaceID, OperationKey: "GET /orders/{id}", UsedFields: []string{used}}))
			}
			result, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
			requireOK(t, err)
			id := result.ChangeSet.ID
			respond := func(who string, r domain.AckResponse, previous string) (coordinator.ResponseResult, error) {
				return c.Respond(ctx, id, coordinator.ConsumerResponse{ConsumerServiceID: who, Response: r, ExpectedAcknowledgmentID: &previous})
			}
			run := func(who string, r domain.AckResponse, previous string) string {
				t.Helper()
				a, err := respond(who, r, previous)
				requireOK(t, err)
				if a.ChangeSet.Status != domain.ChangeSetPending || a.PublicationReceipt != nil || a.AcknowledgmentID == "" || len(a.PublishedContracts) != 0 {
					t.Fatalf("unexpected response: %+v", a)
				}
				return a.AcknowledgmentID
			}
			review := func(kind string) string {
				t.Helper()
				r, err := c.GetReview(ctx, id)
				requireOK(t, err)
				a := r.NextAction
				if a.Kind != kind || (a.FinalizationToken != "") != (kind == "finalize") || kind == "finalize" && (a.ServiceID != producer || len(a.FinalizationToken) != 64 || a.Attention != "owner_judgment") {
					t.Fatalf("expected %s: %+v", kind, a)
				}
				return a.FinalizationToken
			}
			unpublished := func() {
				t.Helper()
				active, err := st.GetActiveContract(ctx, base.Contracts[0].InterfaceID)
				requireOK(t, err)
				events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id, Action: "changeset.published"})
				requireOK(t, err)
				if active.ID != base.Contracts[0].ID || len(events) > 0 {
					t.Fatal("published despite failed confirmation")
				}
			}
			if _, err := respond(control, domain.AckReady, "none"); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatal("unaffected service reserved publication", err)
			}
			if _, _, err := c.Acknowledge(ctx, id, buyer, domain.AckReady, "agent", "", nil); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatal("missing response guard", err)
			}
			if _, err := c.Finalize(ctx, id, "", "actor"); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatal("empty token", err)
			}
			if _, err := c.Finalize(ctx, id, strings.Repeat("0", 64), "actor"); !errors.Is(err, domain.ErrConflict) {
				t.Fatal("published without votes", err)
			}
			for _, who := range []string{buyer, export} {
				r, err := c.GetConsumerReview(ctx, id, who, false)
				requireOK(t, err)
				if r.FinalApproval || r.NeedsProducer || r.State != "required" {
					t.Fatal(r)
				}
			}
			// The first consumer can withhold automatic publication, even if
			// the last reviewer uses a traditional approval.
			first := run(buyer, domain.AckReady, "none")
			review("consumer_review")
			remaining, err := c.GetConsumerReview(ctx, id, export, false)
			requireOK(t, err)
			if !remaining.NeedsProducer || remaining.FinalApproval || remaining.NextAction.OtherOutstandingConsumers != 0 {
				t.Fatal(remaining)
			}
			run(export, domain.AckApproved, "none")
			token := review("finalize")
			if _, _, err := c.Acknowledge(ctx, id, buyer, domain.AckApproved, "agent", "", nil); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatal("blindly cleared hold", err)
			}
			if _, err := respond(buyer, domain.AckBlocked, "none"); !errors.Is(err, domain.ErrConflict) {
				t.Fatal("stale response accepted", err)
			}
			block := run(buyer, domain.AckBlocked, first)
			review("resolve_block")
			if _, err := c.Finalize(ctx, id, token, "producer"); !errors.Is(err, domain.ErrConflict) {
				t.Fatal("ignored withdrawal", err)
			}
			// Reverse order and the same final votes still need a new review.
			run(buyer, domain.AckReady, block)
			next := review("finalize")
			if token == next {
				t.Fatal("reused token after revocation and new consent")
			}
			if _, err := c.Finalize(ctx, id, token, "producer"); !errors.Is(err, domain.ErrConflict) {
				t.Fatal("stale token accepted", err)
			}
			broken := coordinator.New(failingAudit{st}, reg, nil, false)
			if _, err := broken.Finalize(ctx, id, next, "producer"); err == nil || !strings.Contains(err.Error(), "audit unavailable") {
				t.Fatal("lost audit event", err)
			}
			unpublished()
			if review("finalize") != next {
				t.Fatal("rollback changed review")
			}
			results := make(chan error, 2)
			for range 2 {
				go func() {
					r, err := c.Finalize(ctx, id, next, "producer")
					if err == nil && (r.PublicationReceipt == nil || r.AcknowledgmentID != "" || r.ChangeSet.Status != domain.ChangeSetPublished || r.ChangeSet.ForcePublished || len(r.PublishedContracts) != 1) {
						err = errors.New("incorrect publication result")
					}
					results <- err
				}()
			}
			one, two := <-results, <-results
			if one != nil {
				one, two = two, one
			}
			if one != nil || !errors.Is(two, domain.ErrConflict) {
				t.Fatal("competing publications", one, two)
			}
			review("closed")
			events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id, Action: "changeset.published"})
			requireOK(t, err)
			if len(events) != 1 || events[0].Actor != "producer" || events[0].Payload["finalization_token"] != next {
				t.Fatal("missing producer audit", events)
			}
			receipt, err := c.GetReceipt(ctx, store.ReleaseLookup{ChangeSetID: id})
			requireOK(t, err)
			if receipt.Document.FinalizationToken != next || receipt.Document.Decision != "approved" {
				t.Fatal("incorrect receipt")
			}
			policy := coordinator.ReleasePolicy{SHA256: receipt.SHA256, ContractID: receipt.Document.Interfaces[0].ContractID, Consumers: []string{buyer, export}}
			requireOK(t, receipt.Verify(policy))
			policy.RequireProducerConfirmation = true
			if err := receipt.Verify(policy); err == nil {
				t.Fatal("dev server has no independent producer identity")
			}
			policy.RequireProducerConfirmation = false
			policy.Consumers = append(policy.Consumers, control)
			if err := receipt.Verify(policy); err == nil {
				t.Fatal("credited unrelated consumer")
			}
		})
	}
}

func TestFinalizationCannotBypassUnknownCaller(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, true)
			producer, buyer := impactService(t, st), impactService(t, st)
			base, err := c.Publish(ctx, submission(producer, ordersHTTPv1+`  /legacy:
    get:
      responses:
        "200":
          description: OK
`))
			requireOK(t, err)
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: buyer,
				Source: domain.SourceDeclared, OperationKey: "GET /legacy", InterfaceID: base.Contracts[0].InterfaceID}))
			proposal, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
			requireOK(t, err)
			id := proposal.ChangeSet.ID
			_, err = c.Respond(ctx, id, coordinator.ConsumerResponse{Response: domain.AckReady, ExpectedAcknowledgmentID: new("none"), ConsumerServiceID: buyer})
			requireOK(t, err)
			review, err := c.GetReview(ctx, id)
			requireOK(t, err)
			token := review.NextAction.FinalizationToken
			if token == "" {
				t.Fatal(review.NextAction)
			}
			// A new observation has no consumer identity and cannot be accounted
			// for by the consent on the unrelated retired operation.
			requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: producer, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/42", CallCount: 1}))
			now, err := c.GetReview(ctx, id)
			requireOK(t, err)
			if now.NextAction.Kind != "trace_callers" || now.NextAction.FinalizationToken != "" || len(now.CoverageGaps) != 1 {
				t.Fatal(now.NextAction)
			}
			if _, err := c.Finalize(ctx, id, token, "owner"); !errors.Is(err, domain.ErrConflict) {
				t.Fatal("published with an unknown caller", err)
			}
			_, _, err = c.ForcePublishChangeSet(ctx, id, "admin", "emergency correction")
			requireOK(t, err)
			r, err := c.GetReceipt(ctx, store.ReleaseLookup{ChangeSetID: id})
			requireOK(t, err)
			if r.Document.Decision != "overridden" || r.Document.FinalizationToken != "" || len(r.Document.Obligations) != 1 || r.Document.Obligations[0].Satisfied {
				t.Fatal("override incorrectly counted as producer confirmation", r.Document)
			}
		})
	}
}
