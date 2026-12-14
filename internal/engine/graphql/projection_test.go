package graphqlengine_test

import (
	"strings"
	"testing"

	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
)

func TestGraphQLResponseIndex(t *testing.T) {
	const schema = `schema { query: Catalog mutation: Write subscription: Feed }
	type Catalog { item: Item, items: [[Item!]!]!, quote: Quote }
	type Write { add: Item }
	type Feed { updates: [Item] }
	type Item { id: ID!, quote: Quote, history: [Quote!]!, backup: Estimate }
	type Quote { id: ID!, amount: Int!, price: Price }
	type Price { cents: Int!, currency: String! }
	type Estimate { amount: Int! }`
	idx := graphqlengine.NewResponseIndex(schema)
	if idx == nil {
		t.Fatal("missing index")
	}
	for _, op := range []string{"Catalog.item", "Catalog.items", "Write.add", "Feed.updates"} {
		for _, tc := range []struct {
			field, change string
			excludes      bool
		}{
			{"quote", "Quote.amount", false},
			{"history", "Quote.amount", false},
			{"quote", "Price.cents", false},
			{"quote.price", "Price.cents", false},
			{"quote.price.cents", "Price.cents", false},
			{"quote.price.cents", "Item.quote", false},
			{"quote.price.cents", "Quote.price", false},
			{"quote.price.currency", "Price.cents", true},
			{"quote.id", "Quote.amount", true},
			{"quote", "Estimate.amount", true},
			{"backup.amount", "Quote.amount", true},
			{"backup", "Quote.amount", true},
			{"id", "Quote.id", true},
			{"quote", "", true},
			{"history.price.currency", "", true},
			{"quote.ammount", "Quote.amount", false},
			{"quote.id.price", "Quote.amount", false},
			{"quote..amount", "Price.cents", false},
			{"quote.", "Price.cents", false},
			{"alias", "Price.cents", false},
			{"id", "Unknown.field", false},
		} {
			if got := idx.Excludes(op, tc.field, tc.change); got != tc.excludes {
				t.Errorf("%s selection %q excludes %q = %v, want %v", op, tc.field, tc.change, got, tc.excludes)
			}
		}
	}
	if !idx.Excludes("Catalog.quote", "id", "Quote.amount") || idx.Excludes("Catalog.unknown", "id", "Quote.amount") {
		t.Fatal("incorrect root field resolution")
	}
}

func TestGraphQLResponseIndexConservative(t *testing.T) {
	const schema = `type Query { node: Node item: Item result: Result }
	interface Node { id: ID! }
	union Result = Item | Other
	type Other { value: String }
	type Item implements Node { id: ID!, child: Item, tags: [Tag], metadata: Metadata }
	type Tag { label: String!, children: [Tag!]! }
	type Metadata { source: Result }`
	idx := graphqlengine.NewResponseIndex(schema)
	for _, tc := range []struct{ op, path string }{
		{"Query.node", "id"},
		{"Query.result", "value"},
		{"Query.item", "metadata"},
		{"Query.item", "metadata.source.value"},
		{"Query.item", "child"},
		{"Query.item", strings.Repeat("child.", 40) + "id"},
	} {
		if idx.Excludes(tc.op, tc.path, "Item.id") {
			t.Errorf("unresolved projection %s %s suppressed review", tc.op, tc.path)
		}
	}
	if idx.Excludes("Query.item", "tags", "Tag.label") || !idx.Excludes("Query.item", "tags", "Item.id") {
		t.Fatal("recursive object selection missed descendants or included its parent")
	}
	if graphqlengine.NewResponseIndex("invalid").Excludes("Query.node", "id", "Item.id") {
		t.Fatal("an unreadable baseline cannot verify projections")
	}
}
