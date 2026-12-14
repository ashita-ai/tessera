package graphqlengine_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/ashita-ai/tessera/internal/domain"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
)

// Exercise the query validator independently of the compatibility engine.
func assertInvalidated(t *testing.T, before, after, query string) {
	t.Helper()
	for i, spec := range []string{before, after} {
		schema, err := gqlparser.LoadSchema(&ast.Source{Input: spec})
		if err != nil {
			t.Fatal(err)
		}
		if _, errs := gqlparser.LoadQuery(schema, query); (len(errs) == 0) != (i == 0) {
			t.Fatalf("query %q should validate only against the baseline (schema %d, errors %v)", query, i, errs)
		}
	}
}

func assertRelationship(t *testing.T, before, after string, mode domain.CompatibilityMode, code, path string, breaking bool, ops ...string) {
	t.Helper()
	diff, err := graphqlengine.New().Diff(before, after, mode)
	if err != nil || len(diff.Changes) != 1 || diff.IsBreaking != breaking {
		t.Fatalf("%s in %s mode: %+v, %v", code, mode, diff, err)
	}
	ch := diff.Changes[0]
	if ch.Code != code || ch.Path != path || ch.Direction != "operation" || ch.Message == "" ||
		(ch.Suggestion != "") != breaking || !slices.Equal(ch.AffectedOperations, ops) {
		t.Fatalf("unexpected %s change: %+v", mode, ch)
	}
}

func TestGraphQLRootReassignment(t *testing.T) {
	const before = `schema { query: Store, mutation: Write }
	type Store { name: String!, info: String }
	type Catalog { price: Int!, info: String }
	type Write { reset: Boolean! }`
	after := strings.Replace(before, "query: Store", "query: Catalog", 1)
	assertInvalidated(t, before, after, "{ name }")
	assertInvalidated(t, before, after, "{ ... on Store { info } }")
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
		assertRelationship(t, before, after, mode, "GQL_ROOT_CHANGED", "schema.query", mode != domain.CompatNone, "Store.info", "Store.name")
	}
}

func TestGraphQLRootRemovalAndAddition(t *testing.T) {
	const before = `schema { query: Query, mutation: Write, subscription: Events }
	type Query { status: String }
	type Write { save: Boolean! }
	type Events { saved: Boolean! }`
	for _, tc := range []struct{ role, root, field string }{
		{"mutation", "Write", "save"},
		{"subscription", "Events", "saved"},
	} {
		after := strings.Replace(before, ", "+tc.role+": "+tc.root, "", 1)
		assertInvalidated(t, before, after, tc.role+" { "+tc.field+" }")
		for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
			assertRelationship(t, before, after, mode, "GQL_ROOT_REMOVED", "schema."+tc.role,
				mode == domain.CompatBackward || mode == domain.CompatFull, tc.root+"."+tc.field)
			assertRelationship(t, after, before, mode, "GQL_ROOT_ADDED", "schema."+tc.role,
				mode == domain.CompatForward || mode == domain.CompatFull, tc.root+"."+tc.field)
		}
	}
	// Deleting a root-only type together with its binding should not
	// produce another, interface-wide GQL_TYPE_REMOVED conflict.
	after := strings.Replace(before, ", mutation: Write", "", 1)
	after = strings.Replace(after, "type Write { save: Boolean! }", "", 1)
	assertRelationship(t, before, after, domain.CompatBackward, "GQL_ROOT_REMOVED", "schema.mutation", true, "Write.save")
	assertRelationship(t, before, after, domain.CompatForward, "GQL_ROOT_REMOVED", "schema.mutation", false, "Write.save")
}

func TestGraphQLInterfaceFragments(t *testing.T) {
	const before = `interface Entity { id: ID! }
	type Item implements Entity { id: ID!, price: Int! }
	type Order implements Entity { id: ID! }
	type Page { results: [Entity!]! }
	type Query { node: Entity, item: Item, page: Page, other: Order }`
	after := strings.Replace(before, "Item implements Entity", "Item", 1)
	assertInvalidated(t, before, after, "{ node { ... on Item { price } } }")
	assertInvalidated(t, before, after, "{ item { ... on Entity { id } } }")
	ops := []string{"Query.item", "Query.node", "Query.page"}
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
		assertRelationship(t, before, after, mode, "GQL_INTERFACE_IMPLEMENTATION_REMOVED", "Item.implements.Entity",
			mode == domain.CompatBackward || mode == domain.CompatFull, ops...)
		assertRelationship(t, after, before, mode, "GQL_INTERFACE_IMPLEMENTATION_ADDED", "Item.implements.Entity",
			mode == domain.CompatForward || mode == domain.CompatFull, ops...)
	}
}

func TestGraphQLNewImplementationOnOlderServers(t *testing.T) {
	const before = `interface Entity { id: ID! }
	type Order implements Entity { id: ID! }
	type Query { node: Entity, other: Order }`
	const after = before + ` type Item implements Entity { id: ID!, price: Int! }`
	assertInvalidated(t, after, before, "{ node { ... on Item { price } } }")
	diff, err := graphqlengine.New().Diff(before, after, domain.CompatForward)
	if err != nil || diff.BreakingCount != 1 {
		t.Fatalf("unexpected diff: %+v, %v", diff, err)
	}
	for _, ch := range diff.Changes {
		if ch.Severity == domain.SeverityBreaking && (ch.Code != "GQL_INTERFACE_IMPLEMENTATION_ADDED" || !slices.Equal(ch.AffectedOperations, []string{"Query.node"})) {
			t.Fatalf("unexpected impact: %+v", ch)
		}
	}
}

func TestGraphQLEquivalentRelationships(t *testing.T) {
	const before = `interface Entity { id: ID! }
	interface Named { name: String! }
	type Item implements Entity & Named { id: ID!, name: String! }
	type Query { item: Entity }`
	for _, replacement := range []string{"Named & Entity", "Named"} {
		after := "schema { query: Query }\n" + strings.Replace(before, "Entity & Named", replacement, 1)
		if replacement == "Named" {
			after += "\nextend type Item implements Entity"
		}
		if diff, err := graphqlengine.New().Diff(before, after, domain.CompatFull); err != nil || len(diff.Changes) != 0 {
			t.Fatalf("equivalent schema produced a change: %+v, %v", diff, err)
		}
	}
}
