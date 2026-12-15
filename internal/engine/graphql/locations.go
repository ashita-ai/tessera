package graphqlengine

import (
	"strings"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/lexer"
)

// OperationSite is a root field's one-based, inclusive physical line range.
type OperationSite struct {
	Start, End int
}

// OperationSites uses Parse's resolved root names, including type extensions.
// A site begins at the field name and ends after the return type and any
// directives. Descriptions, other types and ambiguous root bindings are omitted.
func OperationSites(raw string) map[string]OperationSite {
	src := &ast.Source{Name: "schema.graphql", Input: raw}
	schema, err := gqlparser.LoadSchema(src)
	if err != nil {
		return nil
	}
	uses := map[*ast.Definition]int{}
	for _, root := range []*ast.Definition{schema.Query, schema.Mutation, schema.Subscription} {
		uses[root]++
	}
	starts := map[int]string{}
	for root, count := range uses {
		if root == nil || count != 1 {
			continue
		}
		for _, field := range root.Fields {
			if pos := field.Position; pos != nil && pos.Src == src && !strings.HasPrefix(field.Name, "__") {
				starts[pos.Start] = root.Name + "." + field.Name
			}
		}
	}

	// The AST records only the field name's token. Stream the same lexer
	// to find its final token. Object defaults and strings in field or
	// directive arguments cannot end a field while parentheses are open.
	sites := map[string]OperationSite{}
	tokens := lexer.New(src)
	var key string
	var site OperationSite
	depth := 0
	for {
		t, err := tokens.ReadToken()
		if err != nil {
			return nil
		}
		if t.Kind == lexer.EOF {
			return sites
		}
		next := starts[t.Pos.Start]
		if depth == 0 && (next != "" || t.Kind == lexer.BraceR || t.Kind == lexer.String || t.Kind == lexer.BlockString) {
			if key != "" {
				sites[key] = site
			}
			key = next
			site = OperationSite{Start: t.Pos.Line}
		}
		if key == "" || t.Kind == lexer.Comment {
			continue
		}
		switch t.Kind {
		case lexer.ParenL:
			depth++
		case lexer.ParenR:
			depth--
		}
		site.End = t.Pos.Line
	}
}
