package coordinator_test

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestGraphQLRelationshipReview(t *testing.T) {
	const before = `schema { query: Store, mutation: Write }
	interface Entity { id: ID! }
	type Item implements Entity { id: ID!, price: Int! }
	type Order implements Entity { id: ID! }
	input Locator { id: ID, sku: String }
	type Store { node(by: Locator): Entity }
	type Catalog { count: Int }
	type Write { save: Boolean! }`
	for _, tc := range []struct{ name, after, code string }{
		{"interface", strings.Replace(before, "Item implements Entity", "Item", 1), "GQL_INTERFACE_IMPLEMENTATION_REMOVED"},
		{"oneOf", strings.Replace(before, "input Locator", "input Locator @oneOf", 1), "GQL_INPUT_ONEOF_ADDED"},
		{"root", strings.Replace(before, "query: Store", "query: Catalog", 1), "GQL_ROOT_CHANGED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, "sqlite://:memory:")
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(graphqlengine.New()), nil, false)
			for _, id := range []string{"store", "reader", "writer"} {
				requireOK(t, st.CreateService(ctx, &domain.Service{ID: id, Name: id}))
			}
			in := coordinator.PublishInput{ServiceID: "store", Interfaces: []coordinator.InterfaceSubmission{{
				InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: before,
			}}}
			initial, err := c.Publish(ctx, in)
			requireOK(t, err)
			for id, op := range map[string]string{"reader": "Store.node", "writer": "Write.save"} {
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
					ConsumerServiceID: id, ProducerServiceID: "store", OperationKey: op,
					Source: domain.SourceDeclared, UsedFields: []string{"price"},
				}))
			}
			in.Interfaces[0].RawSpec = tc.after
			check, err := c.Check(ctx, in)
			requireOK(t, err)
			if check.SafeToShip || len(check.AffectedServices) != 1 || check.AffectedServices[0].ServiceID != "reader" {
				t.Fatalf("expected only Store.node to require review: %+v", check)
			}
			steps := check.AffectedServices[0].MigrationSteps
			if len(steps) != 1 || steps[0].Operation != "Store.node" || steps[0].Code != tc.code || steps[0].Action == "" {
				t.Fatalf("unexpected migration steps: %+v", steps)
			}
			if tc.name == "oneOf" && !strings.Contains(steps[0].Action, "exactly one non-null field in Locator") {
				t.Fatalf("missing input guidance: %+v", steps)
			}
			in.CheckToken = check.CheckToken
			result, err := c.Publish(ctx, in)
			requireOK(t, err)
			active, err := st.GetActiveContract(ctx, initial.Contracts[0].InterfaceID)
			requireOK(t, err)
			if result.Action != "proposal_created" || active.ID != initial.Contracts[0].ID {
				t.Fatalf("incompatible schema bypassed review: %+v", result)
			}
		})
	}
}
