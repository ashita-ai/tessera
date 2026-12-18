package graphqlengine_test

import (
	"slices"
	"testing"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/ashita-ai/tessera/internal/domain"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
)

func TestOptionalInputsFollowCallerDirection(t *testing.T) {
	const before = `input Filter { id: ID } type Query { order(filter: Filter): String status: String }`
	const after = `input Filter { id: ID locale: String } type Query { order(filter: Filter currency: String! = "USD"): String status: String }`
	old := gqlparser.MustLoadSchema(&ast.Source{Input: before})
	next := gqlparser.MustLoadSchema(&ast.Source{Input: after})
	for _, q := range []string{`{ order(filter: { id: "1" }) }`, `{ status }`, `{ order(currency: "EUR") }`, `{ order(filter: { locale: "en" }) }`} {
		_, oldErr := gqlparser.LoadQuery(old, q)
		_, newErr := gqlparser.LoadQuery(next, q)
		usesAddition := q == `{ order(currency: "EUR") }` || q == `{ order(filter: { locale: "en" }) }`
		if (len(oldErr) > 0) != usesAddition || len(newErr) > 0 {
			t.Fatalf("validation for %s: old=%v new=%v", q, oldErr, newErr)
		}
	}
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
		d, err := graphqlengine.New().Diff(before, after, mode)
		if err != nil {
			t.Fatal(err)
		}
		if d.IsBreaking != (mode == domain.CompatFull || mode == domain.CompatForward) || len(d.Changes) != 2 {
			t.Fatalf("%s %+v", mode, d)
		}
		for _, ch := range d.Changes {
			if ch.Direction != "request" || (ch.Operation != "Query.order" && !slices.Equal(ch.AffectedOperations, []string{"Query.order"})) {
				t.Fatalf("lost operation scope: %+v", ch)
			}
		}
	}
}
