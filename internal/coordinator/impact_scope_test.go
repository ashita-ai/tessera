package coordinator_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func impactService(t *testing.T, st *sqlstore.SQLStore) string {
	t.Helper()
	svc := &domain.Service{Name: uuid.NewString()}
	requireOK(t, st.CreateService(t.Context(), svc))
	return svc.ID
}

func TestImpactSharedOperationCoverage(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer, billing, internal := impactService(t, st), impactService(t, st), impactService(t, st)
			published, err := c.Publish(ctx, submission(producer, ordersHTTPv1, ordersHTTPv1))
			requireOK(t, err)
			const op = "GET /orders/{id}"
			requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{
				ServiceID: producer, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/7", CallCount: 9,
			}))
			declare := func(consumer string, index int) {
				t.Helper()
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
					ProducerServiceID: producer, ConsumerServiceID: consumer, InterfaceID: published.Contracts[index].InterfaceID,
					OperationKey: op, UsedFields: []string{"currency"},
				}))
			}
			declare(internal, 1)
			edit := submission(producer, ordersHTTPv2BreakCurrency)
			missing, err := c.Check(ctx, edit)
			requireOK(t, err)
			if missing.SafeToShip || len(missing.AffectedServices) > 0 || !slices.Equal(missing.CoverageGaps, []string{op}) {
				t.Fatalf("the private interface accounted for a public break: %+v", missing)
			}
			declare(billing, 0)
			// Reusing the same key on the other interface must not move
			// billing's public declaration or replace its field list.
			private := &domain.ServiceDependency{
				ProducerServiceID: producer, ConsumerServiceID: billing, InterfaceID: published.Contracts[1].InterfaceID,
				OperationKey: op, UsedFields: []string{"id"},
			}
			requireOK(t, st.UpsertDependency(ctx, private))
			rows, err := st.ListDependencies(ctx, billing, producer)
			requireOK(t, err)
			if len(rows) != 2 || rows[0].InterfaceName == "" || rows[1].InterfaceName == "" || rows[0].InterfaceName == rows[1].InterfaceName {
				t.Fatalf("lost interface scopes: %+v", rows)
			}
			check, err := c.Check(ctx, edit)
			requireOK(t, err)
			if len(check.CoverageGaps) != 0 || len(check.AffectedServices) != 1 || check.AffectedServices[0].ServiceID != billing {
				t.Fatalf("missed the explicitly scoped consumer: %+v", check)
			}
			edit.CheckToken = check.CheckToken
			result, err := c.Publish(ctx, edit)
			requireOK(t, err)
			if result.ChangeSet == nil {
				t.Fatal("missing public review")
			}
			resolved, contracts, err := c.Acknowledge(ctx, result.ChangeSet.ID, billing, domain.AckApproved, "reader", "tested", nil)
			requireOK(t, err)
			if resolved.Status != domain.ChangeSetPublished || len(contracts) != 1 || contracts[0].InterfaceID != published.Contracts[0].InterfaceID {
				t.Fatal("an unrelated duplicate operation stranded the approved review")
			}
		})
	}
}

func TestImpactRetiredEvidenceCannotEnablePublication(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			registry := engine.NewRegistry(openapi.New())
			c := coordinator.New(st, registry, nil, false)
			producer, caller := impactService(t, st), impactService(t, st)
			_, err = c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			edit := submission(producer, ordersHTTPv2BreakCurrency)
			for _, src := range []domain.DependencySource{domain.SourceStatic, domain.SourceOTLP} {
				d := domain.ServiceDependency{
					ProducerServiceID: producer, ConsumerServiceID: caller, OperationKey: "GET /retired", Source: src,
				}
				if src == domain.SourceOTLP {
					d.CallCount = 5
				}
				requireOK(t, st.UpsertDependency(ctx, &d))
				check, err := c.Check(ctx, edit)
				requireOK(t, err)
				if check.SafeToShip || !check.RequiresProposal || len(check.AffectedServices) > 0 {
					t.Fatalf("retired %s evidence authorized a breaking change: %+v", src, check)
				}
			}
			// A client span can arrive without a matching server span. The
			// zero-traffic exception cannot erase those known calls.
			permissive := coordinator.New(st, registry, nil, true)
			result, err := permissive.Publish(ctx, edit)
			requireOK(t, err)
			if result.ChangeSet == nil || len(result.Contracts) != 0 {
				t.Fatalf("lost client traffic: %+v", result)
			}
		})
	}
}

func TestImpactProjectionTyposAcrossProtocols(t *testing.T) {
	const gql = "type Query { price: Price } type Price { id: ID currency: String }"
	const proto = `syntax="proto3"; package shop; message Empty {}
message Price { string id=1; string currency=2; }
service Prices { rpc Read(Empty) returns (Price); }`
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New(), grpcengine.New(), graphqlengine.New()), nil, false)
			for _, tc := range []struct {
				protocol          domain.Protocol
				op, before, after string
			}{
				{domain.ProtocolOpenAPI, "GET /orders/{id}", ordersHTTPv1, ordersHTTPv2BreakCurrency},
				{domain.ProtocolGraphQL, "Query.price", gql, strings.Replace(gql, "currency: String", "", 1)},
				{domain.ProtocolGRPC, "shop.Prices/Read", proto, strings.Replace(proto, "string currency=2;", "", 1)},
			} {
				t.Run(string(tc.protocol), func(t *testing.T) {
					producer, consumer := impactService(t, st), impactService(t, st)
					input := coordinator.PublishInput{ServiceID: producer, Interfaces: []coordinator.InterfaceSubmission{{
						InterfaceName: "public", Protocol: tc.protocol, RawSpec: tc.before,
					}}}
					_, err := c.Publish(ctx, input)
					requireOK(t, err)
					input.Interfaces[0].RawSpec = tc.after
					add := func(src domain.DependencySource, key string, fields ...string) {
						t.Helper()
						requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
							ConsumerServiceID: consumer, ProducerServiceID: producer, Source: src, OperationKey: key, UsedFields: fields,
						}))
					}
					add(domain.SourceOTLP, tc.op)
					add(domain.SourceStatic, "*")
					add(domain.SourceDeclared, tc.op, "id", "curreny")
					proposal, err := c.Publish(ctx, input)
					requireOK(t, err)
					if proposal.ChangeSet == nil || len(proposal.AffectedServices) != 1 {
						t.Fatalf("typo suppressed caller: %+v", proposal)
					}
					steps := proposal.AffectedServices[0].MigrationSteps
					if len(steps) != 1 || steps[0].FieldPath != "currency" || steps[0].Operation != tc.op {
						t.Fatalf("incorrect work: %+v", steps)
					}
					add(domain.SourceDeclared, tc.op, "id")
					check, err := c.Check(ctx, input)
					requireOK(t, err)
					if !check.SafeToShip || len(check.AffectedServices) > 0 {
						t.Fatalf("valid narrow projection still blocked: %+v", check)
					}
					_, _, err = c.Acknowledge(ctx, proposal.ChangeSet.ID, consumer, domain.AckApproved, "reviewer", "", nil)
					requireReviewConflict(t, err, "CHANGESET_IMPACT_CHANGED")
					// The specific declaration cannot validate a second, wider
					// projection with an unknown field.
					add(domain.SourceDeclared, "*", "curreny")
					check, err = c.Check(ctx, input)
					requireOK(t, err)
					if check.SafeToShip || len(check.AffectedServices) != 1 {
						t.Fatalf("specific projection overrode invalid wildcard: %+v", check)
					}
					add(domain.SourceDeclared, "*", "id")
					check, err = c.Check(ctx, input)
					requireOK(t, err)
					if !check.SafeToShip || len(check.AffectedServices) > 0 {
						t.Fatalf("verified wildcard blocked an unaffected caller: %+v", check)
					}
				})
			}
		})
	}
}

func TestImpactWildcardAndSharedKeysUseTheirOwnFields(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
	producer, caller := impactService(t, st), impactService(t, st)
	// Only the public contract has an id. A projection matching public
	// cannot prove the same consumer is unaffected on internal.
	rename := strings.NewReplacer(" id:", " ref:", "[id,", "[ref,")
	private, next := rename.Replace(ordersHTTPv1), rename.Replace(ordersHTTPv2BreakCurrency)
	_, err = c.Publish(ctx, submission(producer, ordersHTTPv1, private))
	requireOK(t, err)
	for _, key := range []string{"GET /orders/{id}", "*"} {
		dep := &domain.ServiceDependency{
			ProducerServiceID: producer, ConsumerServiceID: caller, Source: domain.SourceDeclared,
			OperationKey: key, UsedFields: []string{"id"},
		}
		requireOK(t, st.UpsertDependency(ctx, dep))
		check, err := c.Check(ctx, submission(producer, ordersHTTPv2BreakCurrency, next))
		requireOK(t, err)
		if len(check.AffectedServices) != 1 || len(check.AffectedServices[0].MigrationSteps) != 1 ||
			check.AffectedServices[0].MigrationSteps[0].InterfaceName != "internal" {
			t.Fatalf("wrong work for %s: %+v", key, check.AffectedServices)
		}
		requireOK(t, st.DeleteDependency(ctx, dep.ID))
	}
}
