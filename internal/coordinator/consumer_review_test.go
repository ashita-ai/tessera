package coordinator_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestConsumerReviewInbox(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer, consumer, wildcard, control := impactService(t, st), impactService(t, st), impactService(t, st), impactService(t, st)
			const op = "GET /orders/{id}"
			add := func(caller, route, site string, fields ...string) {
				t.Helper()
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: caller, ProducerServiceID: producer,
					OperationKey: route, Source: domain.SourceStatic, CallSite: site, UsedFields: fields}))
			}
			_, err = c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			add(consumer, op, "old.go:3")
			add(wildcard, "*", "unrelated.go:4")
			add(control, "GET /unrelated", "control.go:9")
			propose := func(service, spec string) string {
				t.Helper()
				p, err := c.Publish(ctx, submission(service, spec))
				requireOK(t, err)
				if p.ChangeSet == nil {
					t.Fatal("missing proposal")
				}
				return p.ChangeSet.ID
			}
			first := propose(producer, strings.Replace(ordersHTTPv2BreakCurrency, "Orders HTTP", "Earlier draft", 1))
			id := propose(producer, ordersHTTPv2BreakCurrency)
			_, err = c.Publish(ctx, submission(consumer, ordersHTTPv1))
			requireOK(t, err)
			// Being a producer of another proposal must never put it in this inbox.
			own := propose(consumer, ordersHTTPv2BreakCurrency)
			check := func(target, state, kind, who string, others int, final bool) *coordinator.ConsumerReview {
				t.Helper()
				r, err := c.GetConsumerReview(ctx, id, target, false)
				requireOK(t, err)
				if r.ConsumerID != target || r.ChangeSetID != id || r.State != state || r.NextAction.Kind != kind || r.NextAction.ServiceID != who ||
					r.NextAction.OtherOutstandingConsumers != others || r.FinalApproval != final || r.Proposal == nil {
					t.Fatalf("want %s/%s/%s/%d/%t got %+v", state, kind, who, others, final, r)
				}
				b, err := json.Marshal(r)
				requireOK(t, err)
				if strings.Contains(string(b), "private notes") || strings.Contains(string(b), "raw_spec") || target == consumer && strings.Contains(string(b), "unrelated.go") {
					t.Fatal(string(b))
				}
				return r
			}
			inbox := func(afterID string) *coordinator.ConsumerInbox {
				t.Helper()
				p, err := c.ConsumerInbox(ctx, consumer, afterID, 1)
				requireOK(t, err)
				if len(p.Items) != 1 || p.Items[0].Consumer == nil || !p.Items[0].Consumer.Required || p.Items[0].Consumer.ServiceID != consumer {
					t.Fatalf("bad inbox: %+v", p)
				}
				return p
			}
			if p := inbox(""); p.Items[0].ID != id || p.NextAfterID != id || p.Items[0].Consumer.Response != "" {
				t.Fatal(p)
			}
			if _, err := c.ConsumerInbox(ctx, consumer, own, 1); err == nil {
				t.Fatal("accepted producer cursor")
			}
			if p, err := c.ConsumerInbox(ctx, control, "", 10); err != nil || len(p.Items) != 0 {
				t.Fatal(p, err)
			}
			if _, err := c.ConsumerInbox(ctx, "nonexistent", "", 5); err == nil {
				t.Fatal("missing service looked empty")
			}
			if _, err := c.GetConsumerReview(ctx, id, "nonexistent", false); err == nil {
				t.Fatal("unknown service looked unaffected")
			}
			check(control, "outside_scope", "outside_scope", "", 2, false)
			check(wildcard, "required", "verify_usage", wildcard, 1, false)
			add(consumer, op, "new.go:6")
			r := check(consumer, "required", "consumer_review", consumer, 1, false)
			if r.PreviousID != "none" || r.NextAction.Step.CallSite != "new.go:6" || r.Impact.MigrationSteps[0].CallSite != "new.go:6" {
				t.Fatal(r)
			}
			ack := func(service string, response domain.AckResponse) {
				t.Helper()
				_, _, err := c.Acknowledge(ctx, id, service, response, "agent", "private notes", nil)
				requireOK(t, err)
			}
			ack(wildcard, domain.AckBlocked)
			check(wildcard, "blocked", "resolve_block", producer, 1, false)
			check(consumer, "required", "consumer_review", consumer, 1, false)
			ack(consumer, domain.AckMigrating)
			r = check(consumer, "migrating", "verify_migration", consumer, 1, false)
			if r.PreviousID == "" || r.PreviousID == "none" || inbox("").Items[0].Consumer.Response != domain.AckMigrating {
				t.Fatal(r)
			}
			ack(consumer, domain.AckApproved)
			approved := check(consumer, "approved", "approved", "", 1, false)
			if approved.PreviousID == r.PreviousID || inbox("").Items[0].Consumer.Response != domain.AckApproved {
				t.Fatal(approved)
			}
			check(wildcard, "blocked", "resolve_block", producer, 0, true)
			ack(wildcard, domain.AckApproved)
			if closed := check(consumer, "closed", "closed", "", 0, false); closed.PreviousID != "" || closed.Impact != nil {
				t.Fatal(closed)
			}
			// The anchor just closed, but the next page must still reach the old proposal.
			if p := inbox(id); p.Items[0].ID != first || p.NextAfterID != "" {
				t.Fatal(p)
			}
			id = first
			if stale := check(consumer, "conflict", "rebase", producer, 0, false); stale.ConflictCode != "CHANGESET_STALE" || stale.PreviousID != "" || stale.Impact != nil {
				t.Fatal(stale)
			}
		})
	}
}
