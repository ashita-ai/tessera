package graphqlengine_test

import (
	"maps"
	"strings"
	"testing"

	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
)

func TestOperationSitesResolvedRoots(t *testing.T) {
	const raw = `schema { query: Browse mutation: Edit subscription: Events }
input Filter { tag: String }
type Book { title: String! }
type Query { unrelated: Int }
type Browse {
  """Books 📚
  notAField: Int"""
  books(
    filter: Filter = {
      tag: "title ) }"
    }
  ): [
    Book!
  ]!
  @deprecated(
    reason: """
      use search(input: {}) instead
    """
  )
  # This comment and the next description belong to neither range.
  "Total books"
  count:
    Int!
}
extend type Browse {
  book(id: ID!): Book
}
type Edit { add: Book remove: Boolean }
type Events {
  changed: Book
}`
	want := map[string]graphqlengine.OperationSite{
		"Browse.books":   {Start: 8, End: 19},
		"Browse.count":   {Start: 22, End: 23},
		"Browse.book":    {Start: 26, End: 26},
		"Edit.add":       {Start: 28, End: 28},
		"Edit.remove":    {Start: 28, End: 28},
		"Events.changed": {Start: 30, End: 30},
	}
	for _, spec := range []string{raw, strings.ReplaceAll(raw, "\n", "\r\n")} {
		parsed, err := graphqlengine.New().Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		got := graphqlengine.OperationSites(spec)
		if !maps.Equal(got, want) || len(parsed.Operations) != len(got) {
			t.Fatalf("got %+v, want %+v for %d operations", got, want, len(parsed.Operations))
		}
		for _, op := range parsed.Operations {
			if _, ok := got[op.Key]; !ok {
				t.Errorf("missing location for %s", op.Key)
			}
		}
	}
}

func TestOperationSitesImplicitRoots(t *testing.T) {
	got := graphqlengine.OperationSites(`type Query {
  item: Item # no description on the next field
  total: Int
}
type Item { total: Int }
type Mutation { item: Item }
type Subscription { item: Item }`)
	want := map[string]graphqlengine.OperationSite{
		"Query.item":        {Start: 2, End: 2},
		"Query.total":       {Start: 3, End: 3},
		"Mutation.item":     {Start: 6, End: 6},
		"Subscription.item": {Start: 7, End: 7},
	}
	if !maps.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestOperationSitesRejectUncertainBindings(t *testing.T) {
	for _, raw := range []string{
		`type Query { first: String second: Missing }`,
		`type Query { first: String first: Boolean }`,
		`type Query { first: String`,
		`query Read { first }`,
		`type Shared { field: String }`,
		`schema { query: Both mutation: Both } type Both { field: String }`,
		`schema { query: A query: B } type A { first: ID } type B { second: ID }`,
	} {
		if got := graphqlengine.OperationSites(raw); len(got) != 0 {
			t.Errorf("unexpected sites for %q: %+v", raw, got)
		}
	}
}
