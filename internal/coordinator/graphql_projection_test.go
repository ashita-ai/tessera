package coordinator_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestGraphQLParentProjectionReview(t *testing.T) {
	const before = `type Query { items: [Item!]!, details: Details, estimate: Estimate }
	type Item { id: ID!, details: [Details!]!, backup: Estimate }
	type Details { id: ID!, sum: String! }
	type Estimate { id: ID!, sum: String! }`
	const op = "Query.items"
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(graphqlengine.New()), nil, false)
			producer, parent := impactService(t, st), impactService(t, st)
			in := coordinator.PublishInput{ServiceID: producer, Interfaces: []coordinator.InterfaceSubmission{{
				InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: before,
			}}}
			_, err = c.Publish(ctx, in)
			requireOK(t, err)
			declare := func(caller, key string, fields ...string) {
				t.Helper()
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
					ProducerServiceID: producer, ConsumerServiceID: caller, OperationKey: key, UsedFields: fields,
				}))
			}
			declare(parent, op, "details")
			in.Interfaces[0].RawSpec = strings.Replace(before, "sum: String!", "", 1)
			proposal, err := c.Publish(ctx, in)
			requireOK(t, err)
			if proposal.ChangeSet == nil || len(proposal.AffectedServices) != 1 {
				t.Fatalf("removing a descendant bypassed a parent selection: %+v", proposal)
			}
			steps := proposal.AffectedServices[0].MigrationSteps
			if len(steps) != 1 || steps[0].Path != "Details.sum" || steps[0].Operation != op {
				t.Fatalf("missing nested migration work: %+v", steps)
			}

			// Older catalogs contain only the direct Item fields. The SDL
			// still proves a narrower selection, including matching traces.
			declare(parent, op, "details[].id")
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
				ProducerServiceID: producer, ConsumerServiceID: parent, OperationKey: "*", Source: domain.SourceStatic,
			}))
			for _, source := range []domain.DependencySource{domain.SourceOTLP, domain.SourceStatic} {
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
					ProducerServiceID: producer, ConsumerServiceID: parent, OperationKey: op, Source: source,
				}))
			}
			declare(impactService(t, st), op, "backup.sum")
			declare(impactService(t, st), "Query.details", "id")
			declare(impactService(t, st), "Query.estimate", "sum")
			check, err := c.Check(ctx, in)
			requireOK(t, err)
			if !check.SafeToShip || len(check.AffectedServices) != 0 {
				t.Fatalf("unrelated selections blocked: %+v", check)
			}
			_, _, err = c.Acknowledge(ctx, proposal.ChangeSet.ID, parent, domain.AckApproved, "reviewer", "", nil)
			requireReviewConflict(t, err, "CHANGESET_IMPACT_CHANGED")

			exact, typo, direct := impactService(t, st), impactService(t, st), impactService(t, st)
			declare(exact, op, "[].details[].sum")
			declare(typo, op, "id", "details.smu")
			declare(direct, "Query.details", "sum")
			check, err = c.Check(ctx, in)
			requireOK(t, err)
			want := map[string]string{exact: op, typo: op, direct: "Query.details"}
			if check.SafeToShip || len(check.AffectedServices) != len(want) {
				t.Fatalf("missing readers: %+v", check)
			}
			for _, caller := range check.AffectedServices {
				if !slices.Equal(caller.AffectedOperations, []string{want[caller.ServiceID]}) {
					t.Fatalf("unexpected reader or operation: %+v", caller)
				}
			}
		})
	}
}
