package coordinator_test

import (
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestUnknownOperationCannotAccountForServerTraffic(t *testing.T) {
	const op = "GET /orders/{id}"
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, true)
			for _, src := range []domain.DependencySource{domain.SourceStatic, domain.SourceOTLP, domain.SourceDeclared} {
				producer, consumer := impactService(t, st), impactService(t, st)
				start, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
				requireOK(t, err)
				requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{
					ServiceID: producer, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/secret", CallCount: 17,
				}))
				link := &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: consumer, Source: src, OperationKey: "*"}
				if src == domain.SourceOTLP {
					link.CallCount = 9
				}
				requireOK(t, st.UpsertDependency(ctx, link))
				res, err := c.Publish(ctx, submission(producer, ordersHTTPv2BreakCurrency))
				requireOK(t, err)
				if res.ChangeSet == nil || len(res.AffectedServices) != 1 {
					t.Fatalf("missing consumer for %s", src)
				}
				cs, contracts, err := c.Acknowledge(ctx, res.ChangeSet.ID, consumer, domain.AckApproved, "consumer", "", nil)
				requireOK(t, err)
				if src == domain.SourceDeclared {
					if cs.Status != domain.ChangeSetPublished || len(contracts) != 1 {
						t.Errorf("explicit all-operations declaration did not cover the route")
					}
					continue
				}
				if cs.Status != domain.ChangeSetPending || len(contracts) != 0 {
					t.Errorf("%s unknown operation treated as an identified caller", src)
					continue
				}
				review, err := c.GetReview(ctx, cs.ID)
				requireOK(t, err)
				if !slices.Equal(review.CoverageGaps, []string{op}) || len(review.Acknowledgments) != 1 {
					t.Fatalf("coverage or saved consent missing: %+v", review)
				}
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
					ProducerServiceID: producer, ConsumerServiceID: consumer, InterfaceID: start.Contracts[0].InterfaceID, Source: domain.SourceDeclared, OperationKey: op,
				}))
				review, err = c.GetReview(ctx, cs.ID)
				requireOK(t, err)
				if len(review.CoverageGaps) != 0 {
					t.Fatal("exact caller did not close gap")
				}
			}
		})
	}
}

func TestScopedEvidenceUsesTheRightProjectionRegardlessOfWriteOrder(t *testing.T) {
	const op = "GET /orders/{id}"
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			for _, first := range []int{0, 1} {
				producer, consumer := impactService(t, st), impactService(t, st)
				start, err := c.Publish(ctx, submission(producer, ordersHTTPv1, ordersHTTPv1))
				requireOK(t, err)
				for _, idx := range []int{first, 1 - first} {
					field := []string{"id", "currency"}[idx]
					requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: consumer, InterfaceID: start.Contracts[idx].InterfaceID, OperationKey: op, UsedFields: []string{field}}))
				}
				for _, src := range []domain.DependencySource{domain.SourceOTLP, domain.SourceStatic} {
					edge := &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: consumer, InterfaceID: start.Contracts[0].InterfaceID, OperationKey: op, Source: src}
					if src == domain.SourceOTLP {
						edge.CallCount = 11
					}
					requireOK(t, st.UpsertDependency(ctx, edge))
				}
				public, err := c.Check(ctx, submission(producer, ordersHTTPv2BreakCurrency))
				requireOK(t, err)
				if !public.SafeToShip || len(public.AffectedServices) != 0 {
					t.Errorf("write order %d overrode public projection", first)
				}
				private := submission(producer, ordersHTTPv2BreakCurrency)
				private.Interfaces[0].InterfaceName = "internal"
				hit, err := c.Check(ctx, private)
				requireOK(t, err)
				if hit.SafeToShip || len(hit.AffectedServices) != 1 || hit.AffectedServices[0].ObservedCalls != 0 {
					t.Errorf("wrong private decision for order %d", first)
				}
			}
		})
	}
}
