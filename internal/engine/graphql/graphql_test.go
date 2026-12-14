package graphqlengine_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
)

func TestGraphQLDiff(t *testing.T) {
	eng := graphqlengine.New()
	oldSDL := `
type Query {
  user(id: ID!): User
}
type User {
  id: ID!
  email: String!
}
`
	newSDL := `
type Query {
  user(id: ID!, tenant: String!): User
}
type User {
  id: ID!
  email: String
}
`
	diff, err := eng.Diff(oldSDL, newSDL, domain.CompatBackward)
	if err != nil {
		t.Fatalf("diff graphql: %v", err)
	}
	if !diff.IsBreaking {
		t.Fatalf("expected breaking GraphQL diff")
	}
	codes := map[string]bool{}
	for _, c := range diff.Changes {
		codes[c.Code] = true
	}
	if !codes["GQL_ARG_ADDED_REQUIRED"] || !codes["GQL_FIELD_TYPE_CHANGED"] {
		t.Fatalf("expected GQL_ARG_ADDED_REQUIRED and GQL_FIELD_TYPE_CHANGED, got %+v", diff.Changes)
	}
}

func TestGraphQLCustomRootDefaultsAndUnion(t *testing.T) {
	const before = `
	schema { query: SearchRoot }
	type SearchRoot { find(filter: Filter, limit: Int! = 10): [Result!]! }
	input Filter { skip: Int! = 0 }
	type User { id: ID! }
	type Team { id: ID! }
	union Result = User | Team`
	const after = `
	schema { query: SearchRoot }
	type SearchRoot { find(filter: Filter, limit: Int!): [Result!]! }
	input Filter { skip: Int! }
	type User { id: ID! }
	type Team { id: ID! }
	union Result = User`
	eng := graphqlengine.New()
	diff, err := eng.Diff(before, after, domain.CompatBackward)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"GQL_ARG_DEFAULT_REMOVED":         "SearchRoot.find",
		"GQL_INPUT_FIELD_DEFAULT_REMOVED": "",
		"GQL_UNION_MEMBER_REMOVED":        "",
	}
	for _, ch := range diff.Changes {
		op, ok := want[ch.Code]
		if !ok || op != ch.Operation || ch.Severity != domain.SeverityBreaking {
			t.Errorf("unexpected change: %+v", ch)
		}
		delete(want, ch.Code)
	}
	if len(want) > 0 {
		t.Fatalf("missed %v", want)
	}
	reverse, err := eng.Diff(after, before, domain.CompatBackward)
	if err != nil || reverse.IsBreaking {
		t.Fatalf("restoring defaults should be compatible: %+v %v", reverse, err)
	}
}

func TestGraphQLSharedTypeUsage(t *testing.T) {
	const before = `
	schema { query: Store }
	interface Item { id: ID! }
	type Product implements Item { id: ID!, cost: Float, related: [Product!]! }
	type Account { id: ID!, cost: Float }
	input Filter { term: String, nested: Filter }
	type Store {
		search(filter: Filter): [Item!]!
		product(id: ID!): Product
		account: Account
	}`
	after := strings.Replace(before, "cost: Float, related", "related", 1)
	after = strings.Replace(after, "term: String, ", "", 1)
	diff, err := graphqlengine.New().Diff(before, after, domain.CompatBackward)
	if err != nil || diff.BreakingCount != 2 {
		t.Fatalf("unexpected diff: %+v %v", diff, err)
	}
	want := map[string][]string{
		"Product.cost": {"Store.product", "Store.search"},
		"Filter.term":  {"Store.search"},
	}
	for _, ch := range diff.Changes {
		if ch.Operation != "" || !slices.Equal(ch.AffectedOperations, want[ch.Path]) {
			t.Errorf("incorrect affected roots: %+v", ch)
		}
	}
}

func TestGraphQLUncertainTypeUsage(t *testing.T) {
	const before = `
	directive @filter(input: Filter) on FIELD
	input Filter { mode: Mode! }
	enum Mode { ALL SOME }
	type Query { find(mode: Mode): String, status: String }`
	diff, err := graphqlengine.New().Diff(before, strings.Replace(before, "ALL SOME", "ALL", 1), domain.CompatBackward)
	if err != nil || diff.BreakingCount != 1 || len(diff.Changes[0].AffectedOperations) != 0 {
		t.Fatalf("global directive input narrowed to one operation: %+v %v", diff, err)
	}
}
