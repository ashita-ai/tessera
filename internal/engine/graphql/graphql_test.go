package graphqlengine_test

import (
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
