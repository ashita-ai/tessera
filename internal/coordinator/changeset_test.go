package coordinator_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func submission(serviceID string, specs ...string) coordinator.PublishInput {
	in := coordinator.PublishInput{ServiceID: serviceID}
	for i, spec := range specs {
		in.Interfaces = append(in.Interfaces, coordinator.InterfaceSubmission{
			InterfaceName: []string{"public", "internal"}[i], Protocol: domain.ProtocolOpenAPI, RawSpec: spec,
		})
	}
	return in
}

// File-backed SQLite supports lifecycle tests that close and reopen the pool.
// CI also passes a disposable PostgreSQL database shared by parallel packages.
func testDatabases(t *testing.T) map[string]string {
	t.Helper()
	databases := map[string]string{"sqlite": "sqlite://" + filepath.Join(t.TempDir(), "shared.db")}
	if url := os.Getenv("TESSERA_TEST_POSTGRES"); url != "" {
		databases["postgres"] = url
	}
	return databases
}

func TestPublicationLifecycle(t *testing.T) {
	for name, url := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, url)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			service := func() string {
				s := &domain.Service{Name: uuid.NewString()}
				requireOK(t, st.CreateService(ctx, s))
				return s.ID
			}
			producer, billing, other := service(), service(), service()
			initial, err := c.Publish(ctx, submission(producer, ordersHTTPv1, ordersHTTPv1))
			requireOK(t, err)
			update := strings.Replace(ordersHTTPv1, "amount:\n", "reference: {type: string}\n                  amount:\n", 1)
			bad := submission(producer, update, update)
			bad.Interfaces[1].Version = "1.0.0"
			if _, err = c.Publish(ctx, bad); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("expected duplicate version, got %v", err)
			}
			for _, orig := range initial.Contracts {
				active, err := st.GetActiveContract(ctx, orig.InterfaceID)
				requireOK(t, err)
				if active.ID != orig.ID {
					t.Fatalf("partial publication: %v", active)
				}
			}
			audit, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: producer})
			requireOK(t, err)
			if len(audit) != 1 {
				t.Fatalf("unexpected audit on rollback: %v", audit)
			}
			depend := func(consumer, iface string) {
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: consumer, ProducerServiceID: producer, InterfaceID: iface, OperationKey: "GET /orders/{id}", UsedFields: []string{"currency"}}))
			}
			depend(billing, initial.Contracts[0].InterfaceID)
			depend(other, initial.Contracts[1].InterfaceID)
			propose := func() string {
				res, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency, ordersHTTPv1))
				requireOK(t, err)
				if res.ChangeSet == nil || len(res.ChangeSet.Changes) != 1 || len(res.AffectedServices) != 1 || res.AffectedServices[0].ServiceID != billing || !strings.Contains(res.AffectedServices[0].Reason, "currency") {
					t.Fatalf("incorrect scope: %+v", res)
				}
				return res.ChangeSet.ID
			}
			id := propose()
			retry, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
			requireOK(t, err)
			if retry.Action != "proposal_existing" || retry.ChangeSet.ID != id {
				t.Fatal("duplicate proposal on retry")
			}
			ack := func(consumer string, resp domain.AckResponse) error {
				_, _, err := c.Acknowledge(ctx, id, consumer, resp, "reviewer", "", nil)
				return err
			}
			if !errors.Is(ack(other, domain.AckApproved), domain.ErrInvalidInput) || !errors.Is(ack(billing, "typo"), domain.ErrInvalidInput) {
				t.Fatal("accepted invalid acknowledgment")
			}
			if _, _, err := c.ForcePublishChangeSet(ctx, id, "admin", " "); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatal("accepted blank reason")
			}
			requireOK(t, ack(billing, domain.AckBlocked))
			requireOK(t, ack(billing, domain.AckMigrating))
			res, err := c.Publish(ctx, submission(producer, update, ordersHTTPv1))
			requireOK(t, err)
			if len(res.Contracts) != 1 {
				t.Fatal("untouched sibling republished")
			}
			if !errors.Is(ack(billing, domain.AckApproved), domain.ErrConflict) {
				t.Fatal("stale proposal approved")
			}
			if _, _, err := c.ForcePublishChangeSet(ctx, id, "admin", "override"); !errors.Is(err, domain.ErrConflict) {
				t.Fatal("stale proposal forced")
			}
			review, err := c.GetReview(ctx, id)
			requireOK(t, err)
			if review.Conflict == nil || len(review.Conflict.Details) != 1 || review.Conflict.Details[0].Kind != "baseline" || !strings.Contains(review.Conflict.Details[0].Summary, "reference") {
				t.Fatalf("expected a diff from the reviewed to active spec: %+v", review.Conflict)
			}
			acks, err := st.ListAcknowledgments(ctx, id)
			requireOK(t, err)
			if len(acks) != 1 || acks[0].Response != domain.AckMigrating {
				t.Fatalf("stale ack recorded: %v", acks)
			}
			_, err = c.WithdrawChangeSet(ctx, id, "admin")
			requireOK(t, err)
			id = propose()
			late := service()
			depend(late, initial.Contracts[0].InterfaceID)
			if !errors.Is(ack(billing, domain.AckApproved), domain.ErrConflict) {
				t.Fatal("new consumer missed")
			}
			next, err := c.RefreshChangeSet(ctx, id, "owner")
			requireOK(t, err)
			if next.ID == id || len(next.AffectedServices) != 2 {
				t.Fatalf("refresh missed new consumer: %+v", next)
			}
			id = next.ID
			const n = 2
			results := make(chan error, n)
			for _, consumer := range []string{billing, late} {
				go func() { results <- ack(consumer, domain.AckApproved) }()
			}
			for range n {
				requireOK(t, <-results)
			}
			cs, err := st.GetChangeSet(ctx, id)
			requireOK(t, err)
			if cs.Status != domain.ChangeSetPublished {
				t.Fatal("concurrent approvals did not resolve")
			}
			events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id, Action: "changeset.published"})
			requireOK(t, err)
			if len(events) != 1 {
				t.Fatalf("expected exactly one publication: %v", events)
			}
		})
	}
}

type failingAudit struct{ store.Store }

func (s failingAudit) WithServiceTx(ctx context.Context, id string, fn func(store.Store) error) error {
	return s.Store.WithServiceTx(ctx, id, func(tx store.Store) error { return fn(failingAudit{tx}) })
}

func (failingAudit) AppendAuditEvent(context.Context, *domain.AuditEvent) error {
	return errors.New("audit unavailable")
}

func TestAuditFailureRollsBackPublication(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	svc := &domain.Service{Name: "orders"}
	requireOK(t, st.CreateService(ctx, svc))
	c := coordinator.New(failingAudit{st}, engine.NewRegistry(openapi.New()), nil, false)
	if _, err := c.Publish(ctx, submission(svc.ID, ordersHTTPv1)); err == nil {
		t.Fatal("ignored audit failure")
	}
	ifaces, err := st.ListInterfacesByService(ctx, svc.ID)
	requireOK(t, err)
	if len(ifaces) != 0 {
		t.Fatal("committed without an audit event")
	}
}

func TestConsumerEvidence(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	producer := &domain.Service{Name: "orders"}
	consumer := &domain.Service{Name: "checkout"}
	requireOK(t, st.CreateService(ctx, producer))
	requireOK(t, st.CreateService(ctx, consumer))
	reg := engine.NewRegistry(openapi.New())
	c := coordinator.New(st, reg, nil, false)
	_, err = c.Publish(ctx, submission(producer.ID, ordersHTTPv1))
	requireOK(t, err)
	patch, err := c.Publish(ctx, submission(producer.ID, strings.ReplaceAll(ordersHTTPv1, "Orders HTTP", "Orders API")))
	requireOK(t, err)
	if len(patch.Contracts) != 1 || patch.Contracts[0].Version != "1.0.1" {
		t.Fatalf("lost spec edit: %+v", patch)
	}
	breaking := submission(producer.ID, ordersHTTPv2BreakCurrency)
	check := func(c *coordinator.Coordinator, safe bool, affected int) {
		t.Helper()
		r, err := c.Check(ctx, breaking)
		requireOK(t, err)
		if r.SafeToShip != safe || len(r.AffectedServices) != affected {
			t.Fatalf("unexpected consumer evidence: %+v", r)
		}
	}
	check(c, false, 0)
	permissive := coordinator.New(st, reg, nil, true)
	check(permissive, true, 0)
	requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: producer.ID, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/{id}", CallCount: 5}))
	check(permissive, false, 0)
	add := func(src domain.DependencySource, op string, fields ...string) {
		requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
			ConsumerServiceID: consumer.ID, ProducerServiceID: producer.ID, OperationKey: op, UsedFields: fields, Source: src,
		}))
	}
	add(domain.SourceOTLP, "GET /orders/100")
	check(c, false, 1)
	add(domain.SourceStatic, "*")
	add(domain.SourceStatic, "GET /orders/{id}")
	add(domain.SourceDeclared, "GET /orders/{id}", "id")
	check(c, true, 0)
	add(domain.SourceDeclared, "GET /orders/{id}", "currency")
	check(c, false, 1)
	bad := breaking
	bad.Interfaces[0].CompatibilityMode = "backwaards"
	if _, err := c.Check(ctx, bad); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatal("invalid mode passed")
	}
}

func TestRefreshFieldImpact(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	reg := engine.NewRegistry(openapi.New())
	c := coordinator.New(st, reg, nil, false)
	for _, id := range []string{"orders", "billing", "summary"} {
		requireOK(t, st.CreateService(ctx, &domain.Service{ID: id, Name: id}))
	}
	first, err := c.Publish(ctx, submission("orders", ordersHTTPv1))
	requireOK(t, err)
	const op = "GET /orders/{id}"
	project := func(consumer, field string) {
		requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
			ProducerServiceID: "orders", ConsumerServiceID: consumer, OperationKey: op, UsedFields: []string{field},
		}))
	}
	observe := func() {
		requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
			ProducerServiceID: "orders", ConsumerServiceID: "billing", OperationKey: "GET /orders/1", Source: domain.SourceOTLP, CallCount: 8,
		}))
	}
	project("billing", "currency")
	project("summary", "amount")
	observe()
	spec, _, _ := strings.Cut(ordersHTTPv2BreakCurrency, "                  amount:")
	in := submission("orders", strings.Replace(spec, "[id, amount]", "[id]", 1))
	res, err := c.Publish(ctx, in)
	requireOK(t, err)
	old := res.ChangeSet
	if old == nil || len(old.AffectedServices) != 2 {
		t.Fatalf("expected two consumers: %+v", res)
	}
	for _, svc := range old.AffectedServices {
		field := map[string]string{"billing": "currency", "summary": "amount"}[svc.ServiceID]
		if len(svc.MigrationSteps) != 1 {
			t.Fatalf("wrong scope for %s: %+v", svc.ServiceID, svc.MigrationSteps)
		}
		step := svc.MigrationSteps[0]
		if step.FieldPath != field || step.Code != "RESPONSE_FIELD_REMOVED" || step.Operation != op || !strings.Contains(step.Action, field) {
			t.Fatalf("unexpected plan for %s: %+v", svc.ServiceID, step)
		}
	}
	observe()
	current, err := c.GetReview(ctx, old.ID)
	requireOK(t, err)
	if current.Conflict != nil {
		t.Fatalf("telemetry alone invalidated review: %+v", current.Conflict)
	}
	_, _, err = c.Acknowledge(ctx, old.ID, "billing", domain.AckApproved, "reviewer", "tested", nil)
	requireOK(t, err)
	project("billing", "amount")
	if _, _, err := c.Acknowledge(ctx, old.ID, "summary", domain.AckApproved, "reviewer", "", nil); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("accepted obsolete work")
	}
	preview, err := c.GetReview(ctx, old.ID)
	requireOK(t, err)
	if preview.Conflict == nil || len(preview.Conflict.Details) != 1 {
		t.Fatalf("wrong preview: %+v", preview.Conflict)
	}
	detail := preview.Conflict.Details[0]
	if detail.Name != "billing" || detail.Kind != "changed" || !strings.Contains(detail.Summary, "currency") || !strings.Contains(detail.Summary, "amount") {
		t.Fatalf("missing work change: %+v", detail)
	}
	unavailable := coordinator.New(failingAudit{st}, reg, nil, false)
	if _, err := unavailable.RefreshChangeSet(ctx, old.ID, "owner"); err == nil {
		t.Fatal("refreshed without audit")
	}
	pending, err := st.ListChangeSets(ctx, store.ChangeSetFilter{Status: domain.ChangeSetPending})
	requireOK(t, err)
	if len(pending) != 1 || pending[0].ID != old.ID {
		t.Fatal("failed refresh left a partial review")
	}
	next, err := c.RefreshChangeSet(ctx, old.ID, "owner")
	requireOK(t, err)
	old, err = st.GetChangeSet(ctx, old.ID)
	requireOK(t, err)
	if old.Status != domain.ChangeSetWithdrawn || next.Status != domain.ChangeSetPending || len(next.AffectedServices) != 2 {
		t.Fatal("incorrect refresh state")
	}
	for _, svc := range next.AffectedServices {
		if len(svc.MigrationSteps) != 1 || svc.MigrationSteps[0].FieldPath != "amount" {
			t.Fatalf("stale plan: %+v", svc)
		}
	}
	checkHistory := func(id, action, key, linked string, responses int) {
		t.Helper()
		acks, err := st.ListAcknowledgments(ctx, id)
		requireOK(t, err)
		events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id, Action: action})
		requireOK(t, err)
		if len(acks) != responses || len(events) != 1 || events[0].Payload[key] != linked || events[0].Actor != "owner" {
			t.Fatalf("incorrect history for %s: %+v %+v", id, acks, events)
		}
	}
	checkHistory(old.ID, "changeset.withdrawn", "replacement_changeset_id", next.ID, 1)
	checkHistory(next.ID, "changeset.created", "replaces_changeset_id", old.ID, 0)
	retry, err := c.Publish(ctx, in)
	requireOK(t, err)
	if retry.Action != "proposal_existing" || retry.ChangeSet.ID != next.ID {
		t.Fatal("lost refreshed review on retry")
	}
	project("billing", "id")
	project("summary", "id")
	preview, err = c.GetReview(ctx, next.ID)
	requireOK(t, err)
	if preview.Conflict == nil || len(preview.Conflict.Details) != 2 || preview.Conflict.Details[0].Kind != "removed" {
		t.Fatalf("missing removed consumers: %+v", preview.Conflict)
	}
	empty, err := c.RefreshChangeSet(ctx, next.ID, "owner")
	requireOK(t, err)
	for _, link := range []struct{ id, previous, replacement string }{
		{old.ID, "", next.ID}, {next.ID, old.ID, empty.ID}, {empty.ID, next.ID, ""},
	} {
		review, err := c.GetReview(ctx, link.id)
		requireOK(t, err)
		if review.ReplacesChangeSetID != link.previous || review.ReplacementChangeSetID != link.replacement {
			t.Fatalf("incorrect review links for %+v: %+v", link, review)
		}
	}
	active, err := st.GetActiveContract(ctx, first.Contracts[0].InterfaceID)
	requireOK(t, err)
	if len(empty.AffectedServices) != 0 || empty.Status != domain.ChangeSetPending || active.ID != first.Contracts[0].ID {
		t.Fatal("refresh must never publish implicitly")
	}
}

func TestSharedProtobufImpact(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	c := coordinator.New(st, engine.NewRegistry(grpcengine.New()), nil, false)
	const before = `syntax="proto3";
	package shop;
	service Orders { rpc Get(Empty) returns (Order); rpc Ping(Empty) returns (Empty); }
	message Empty {}
	message Order { Amount amount = 1; }
	message Amount { int32 cents = 1; }`
	for _, id := range []string{"orders", "billing", "monitor", "unknown"} {
		requireOK(t, st.CreateService(ctx, &domain.Service{ID: id, Name: id}))
	}
	in := coordinator.PublishInput{ServiceID: "orders", Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "api", Protocol: domain.ProtocolGRPC, RawSpec: before}}}
	_, err = c.Publish(ctx, in)
	requireOK(t, err)
	const get = "shop.Orders/Get"
	for id, op := range map[string]string{"billing": get, "monitor": "shop.Orders/Ping", "unknown": "*"} {
		requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: id, ProducerServiceID: "orders", OperationKey: op}))
	}
	in.Interfaces[0].RawSpec = strings.Replace(before, "int32", "string", 1)
	r, err := c.Check(ctx, in)
	requireOK(t, err)
	if len(r.AffectedServices) != 2 {
		t.Fatalf("unexpected RPC consumers: %+v", r.AffectedServices)
	}
	for _, svc := range r.AffectedServices {
		if svc.ServiceID == "monitor" || len(svc.MigrationSteps) != 1 || svc.MigrationSteps[0].Operation != get {
			t.Fatalf("unexpected RPC plan: %+v", svc)
		}
	}
}

func TestUnattributedTrafficPreventsAutomaticPublication(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, true)
	for _, id := range []string{"orders", "billing", "archive"} {
		requireOK(t, st.CreateService(ctx, &domain.Service{ID: id, Name: id}))
	}
	const live = "GET /orders/{id}"
	const retired = "GET /legacy"
	initial := ordersHTTPv1 + `  /legacy:
    get:
      responses:
        "200":
          description: OK
`
	first, err := c.Publish(ctx, submission("orders", initial))
	requireOK(t, err)
	requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: "archive", ProducerServiceID: "orders", OperationKey: retired}))
	requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: "orders", Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/1", CallCount: 7}))
	// A caller on /legacy cannot account for GET /orders/1.
	check, err := c.Check(ctx, submission("orders", strings.Replace(initial, ordersHTTPv1, ordersHTTPv2BreakCurrency, 1)))
	requireOK(t, err)
	if check.SafeToShip || len(check.AffectedServices) > 0 || len(check.CoverageGaps) != 1 || check.CoverageGaps[0] != live {
		t.Fatalf("lost coverage gap: %+v", check)
	}
	// When both operations break, record the known approval but wait for
	// the caller on the second route to be identified.
	res, err := c.Publish(ctx, submission("orders", ordersHTTPv2BreakCurrency))
	requireOK(t, err)
	if res.ChangeSet == nil {
		t.Fatal("published before review")
	}
	id := res.ChangeSet.ID
	cs, contracts, err := c.Acknowledge(ctx, id, "archive", domain.AckApproved, "archive", "", nil)
	requireOK(t, err)
	preview, err := c.GetReview(ctx, id)
	requireOK(t, err)
	active, err := st.GetActiveContract(ctx, first.Contracts[0].InterfaceID)
	requireOK(t, err)
	if cs.Status != domain.ChangeSetPending || len(contracts) != 0 || active.ID != first.Contracts[0].ID || len(preview.Acknowledgments) != 1 || len(preview.CoverageGaps) != 1 {
		t.Fatalf("premature publication: %+v", preview)
	}
	requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: "billing", ProducerServiceID: "orders", OperationKey: live, UsedFields: []string{"id"}}))
	preview, err = c.GetReview(ctx, id)
	requireOK(t, err)
	if preview.Conflict != nil || len(preview.CoverageGaps) > 0 {
		t.Fatalf("expected resolved coverage: %+v", preview)
	}
	cs, contracts, err = c.Acknowledge(ctx, id, "archive", domain.AckApproved, "archive", "", nil)
	requireOK(t, err)
	if cs.Status != domain.ChangeSetPublished || len(contracts) != 1 {
		t.Fatal("review did not resolve after identifying caller")
	}
}

func TestUsageEvidenceChangesDuringReview(t *testing.T) {
	for db, dsn := range testDatabases(t) {
		t.Run(db, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer := &domain.Service{Name: uuid.NewString()}
			consumer := &domain.Service{Name: uuid.NewString()}
			requireOK(t, st.CreateService(ctx, producer))
			requireOK(t, st.CreateService(ctx, consumer))
			_, err = c.Publish(ctx, submission(producer.ID, ordersHTTPv1))
			requireOK(t, err)
			record := func(op, site string) {
				t.Helper()
				dep := &domain.ServiceDependency{ProducerServiceID: producer.ID, ConsumerServiceID: consumer.ID, OperationKey: op, Source: domain.SourceStatic, CallSite: site}
				requireOK(t, st.UpsertDependency(ctx, dep))
				if dep.CallSite != site {
					t.Fatalf("lost call site %s", site)
				}
			}
			record("*", "")
			res, err := c.Publish(ctx, submission(producer.ID, ordersHTTPv2BreakCurrency))
			requireOK(t, err)
			check := func(cs *domain.ChangeSet, verify bool, site string) {
				t.Helper()
				if cs == nil || len(cs.AffectedServices) != 1 || !cs.AffectedServices[0].Blocking || len(cs.AffectedServices[0].MigrationSteps) != 1 {
					t.Fatalf("incorrect review scope: %+v", cs)
				}
				step := cs.AffectedServices[0].MigrationSteps[0]
				if step.NeedsUsageCheck != verify || step.CallSite != site {
					t.Fatalf("incorrect call evidence: %+v", step)
				}
			}
			check(res.ChangeSet, true, "")
			const op = "GET /orders/{id}"
			record(op, "client.ts:14")
			if _, _, err = c.Acknowledge(ctx, res.ChangeSet.ID, consumer.ID, domain.AckApproved, "operator", "", nil); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("approved stale inference: %v", err)
			}
			updated, err := c.RefreshChangeSet(ctx, res.ChangeSet.ID, "operator")
			requireOK(t, err)
			check(updated, false, "client.ts:14")
			// A formatting-only change cannot invalidate a migration plan.
			record(op, "client.ts:15")
			_, published, err := c.Acknowledge(ctx, updated.ID, consumer.ID, domain.AckApproved, "operator", "verified", nil)
			requireOK(t, err)
			if len(published) != 1 {
				t.Fatal("line movement prevented publication")
			}
		})
	}
}
