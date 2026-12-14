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

func TestOneOfInputAffectsReachableOperations(t *testing.T) {
	const before = `
	input Locator { id: ID, sku: String }
	input Filter { by: Locator, nested: [Filter!] }
	type Query { find(by: Locator): String, search(filter: Filter): String, status: Boolean }
	type Mutation { archive(by: Locator!): Boolean }`
	after := strings.Replace(before, "input Locator", "input Locator @oneOf", 1)
	for _, query := range []string{
		`{ find(by: {}) }`,
		`{ find(by: {id: null}) }`,
		`{ search(filter: {by: {id: 1, sku: "red"}}) }`,
		`mutation Archive($id: ID) { archive(by: {id: $id}) }`,
	} {
		assertInvalidated(t, before, after, query)
	}

	ops := []string{"Mutation.archive", "Query.find", "Query.search"}
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
		check := func(old, next, code string, breaking bool) {
			t.Helper()
			diff, err := graphqlengine.New().Diff(old, next, mode)
			if err != nil || len(diff.Changes) != 1 || diff.IsBreaking != breaking {
				t.Fatalf("%s in %s mode: %+v, %v", code, mode, diff, err)
			}
			ch := diff.Changes[0]
			if ch.Code != code || ch.Path != "Locator" || ch.Direction != "request" ||
				!slices.Equal(ch.AffectedOperations, ops) || !strings.Contains(ch.Message, "@oneOf") ||
				(ch.Suggestion != "") != breaking {
				t.Fatalf("unexpected %s change: %+v", mode, ch)
			}
		}
		check(before, after, "GQL_INPUT_ONEOF_ADDED", mode == domain.CompatBackward || mode == domain.CompatFull)
		check(after, before, "GQL_INPUT_ONEOF_REMOVED", mode == domain.CompatForward || mode == domain.CompatFull)
	}
}

func TestOneOfInputScope(t *testing.T) {
	const unused = "input Locator { id: ID, sku: String } type Query { status: Boolean }"
	const directive = unused + " directive @select(by: Locator!) on FIELD"
	withOneOf := func(schema string) string {
		return strings.Replace(schema, "input Locator", "input Locator @oneOf", 1)
	}

	// An unused input cannot invalidate an operation. A directive argument
	// can use the same type even if no field signature mentions it.
	eng := graphqlengine.New()
	d, err := eng.Diff(unused, withOneOf(unused), domain.CompatFull)
	if err != nil || d.IsBreaking || len(d.Changes) != 1 || d.Changes[0].Suggestion != "" {
		t.Fatalf("unused input triggered review: %+v, %v", d, err)
	}
	assertInvalidated(t, directive, withOneOf(directive), `{ status @select(by: {id: 1, sku: "red"}) }`)
	d, err = eng.Diff(directive, withOneOf(directive), domain.CompatBackward)
	if err != nil || d.BreakingCount != 1 || len(d.Changes[0].AffectedOperations) != 0 {
		t.Fatalf("lost directive input impact: %+v, %v", d, err)
	}

	// Compare the validated definition, including directives on extensions.
	const direct = "input Locator { id: ID, sku: String } type Query { find(by: Locator): String }"
	d, err = eng.Diff(withOneOf(direct), direct+" extend input Locator @oneOf", domain.CompatFull)
	if err != nil || len(d.Changes) != 0 {
		t.Fatalf("equivalent directive placement: %+v, %v", d, err)
	}
}
