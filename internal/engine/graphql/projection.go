package graphqlengine

import (
	"slices"
	"strings"
	"sync"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/ashita-ai/tessera/internal/engine"
)

// A ResponseIndex resolves projection paths relative to a root operation.
// Stored operation catalogs only contain top-level names. A leaf like
// "amount" can also be declared by several unrelated GraphQL types.
type ResponseIndex struct {
	roots   map[string]string
	objects map[string]map[string]string
	leaves  map[string]bool
	parents func() engine.TypeUsage
}

// NewResponseIndex returns nil when the active SDL can no longer be parsed.
// Nothing can be safely excluded using such a baseline.
func NewResponseIndex(raw string) *ResponseIndex {
	schema, err := gqlparser.LoadSchema(&ast.Source{Name: "active.graphql", Input: raw})
	if err != nil {
		return nil
	}
	idx := &ResponseIndex{
		roots:   make(map[string]string),
		objects: make(map[string]map[string]string),
		leaves:  make(map[string]bool),
	}
	for name, def := range schema.Types {
		if def.IsLeafType() {
			idx.leaves[name] = true
			continue
		}
		if def.Kind != ast.Object || strings.HasPrefix(name, "__") {
			continue
		}
		fields := make(map[string]string, len(def.Fields))
		for _, field := range def.Fields {
			if strings.HasPrefix(field.Name, "__") {
				continue
			}
			// Name unwraps non-null and list modifiers at any depth.
			target := field.Type.Name()
			fields[field.Name] = target
			if def == schema.Query || def == schema.Mutation || def == schema.Subscription {
				idx.roots[name+"."+field.Name] = target
			}
		}
		idx.objects[name] = fields
	}
	idx.parents = sync.OnceValue(idx.parentTypes)
	return idx
}

// Selecting an entire object includes all of its descendants. Index object
// reachability only on demand, visiting recursive types once per origin and
// discarding all partial results if the graph exceeds the engine's budget.
func (idx *ResponseIndex) parentTypes() engine.TypeUsage {
	roots, refs := map[string][]string{}, map[string][]string{}
	for name, fields := range idx.objects {
		roots[name] = []string{name}
		for _, target := range fields {
			if idx.leaves[target] {
				continue
			}
			if idx.objects[target] == nil {
				// An empty type marks paths through interfaces or unions.
				target = ""
			}
			refs[name] = append(refs[name], target)
		}
	}
	return engine.IndexTypeUsage(roots, refs)
}

// Excludes verifies a normalized selection path and rules out a change
// identified by its declaring Type.field. With no change, it verifies just
// the path. An unknown name, abstract result or unresolved graph never
// grants an exemption.
func (idx *ResponseIndex) Excludes(operation, path, change string) bool {
	if idx == nil {
		return false
	}
	owner, member, _ := strings.Cut(change, ".")
	if change != "" && (idx.objects[owner] == nil || member == "" || strings.Contains(member, ".")) {
		return false
	}
	current := idx.roots[operation]
	for depth := 0; depth < 32; depth++ {
		field, rest, more := strings.Cut(path, ".")
		if current == owner && field == member {
			return false
		}
		current = idx.objects[current][field]
		if current == "" {
			return false
		}
		if more {
			path = rest
			continue
		}
		if idx.leaves[current] {
			return true
		}
		if idx.objects[current] == nil {
			return false
		}
		parents := idx.parents()
		if parents == nil {
			return false
		}
		_, abstract := slices.BinarySearch(parents[""], current)
		_, includes := slices.BinarySearch(parents[owner], current)
		return !abstract && !includes
	}
	return false
}
