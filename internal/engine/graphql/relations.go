package graphqlengine

import (
	"fmt"
	"slices"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

func rootOperations(root *ast.Definition) []string {
	var ops []string
	for _, field := range root.Fields {
		if !strings.HasPrefix(field.Name, "__") {
			ops = append(ops, root.Name+"."+field.Name)
		}
	}
	slices.Sort(ops)
	return ops
}

// Compare resolved bindings, not the presence of an explicit schema block.
// Even with identical fields, a different root invalidates type-conditioned
// fragments and changes __typename. Callers are tracked by the old root keys.
func diffRoots(old, next *ast.Schema, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	for _, root := range []struct {
		role          string
		before, after *ast.Definition
	}{
		{"query", old.Query, next.Query},
		{"mutation", old.Mutation, next.Mutation},
		{"subscription", old.Subscription, next.Subscription},
	} {
		ch := domain.DiffChange{Path: "schema." + root.role, Direction: "operation"}
		if root.before != nil {
			ch.OldValue = root.before.Name
		}
		if root.after != nil {
			ch.NewValue = root.after.Name
		}
		if ch.OldValue == ch.NewValue {
			continue
		}
		switch {
		case root.before == nil:
			ch.Code = "GQL_ROOT_ADDED"
			ch.Severity = engine.DirectionalSeverity(mode, false)
			ch.AffectedOperations = rootOperations(root.after)
			ch.Message = fmt.Sprintf("The schema now exposes %s operations on %s", root.role, ch.NewValue)
			ch.Suggestion = fmt.Sprintf("Deploy %s on every server before clients use its %s fields.", ch.NewValue, root.role)
		case root.after == nil:
			ch.Code = "GQL_ROOT_REMOVED"
			ch.Severity = engine.DirectionalSeverity(mode, true)
			ch.AffectedOperations = rootOperations(root.before)
			ch.Message = fmt.Sprintf("The schema no longer exposes %s operations on %s", root.role, ch.OldValue)
			ch.Suggestion = fmt.Sprintf("Keep %s as the %s root until clients retire its operations.", ch.OldValue, root.role)
		default:
			ch.Code = "GQL_ROOT_CHANGED"
			ch.Severity = domain.SeverityBreaking
			ch.AffectedOperations = rootOperations(root.before)
			ch.Message = fmt.Sprintf("The %s root changed from %s to %s, invalidating fragments on %s", root.role, ch.OldValue, ch.NewValue, ch.OldValue)
			ch.Suggestion = fmt.Sprintf("Keep %s as the %s root. Expose replacement fields there and validate persisted operations before switching.", ch.OldValue, root.role)
		}
		if ch.Severity != domain.SeverityBreaking {
			ch.Suggestion = ""
		}
		*changes = append(*changes, ch)
	}
}

// A fragment can select a concrete type through an interface or the
// interface through a concrete result. Reachability of the concrete object
// captures both, using the schema in which the fragment is valid.
func diffImplementations(old, next *ast.Schema, usage engine.TypeUsage, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	var nextUsage engine.TypeUsage
	indexed := false
	for _, name := range userTypeNames(next) {
		before, after := old.Types[name], next.Types[name]
		if after.Kind != ast.Object || (before != nil && before.Kind != ast.Object) {
			continue
		}
		var previous []string
		if before != nil {
			previous = before.Interfaces
		}
		if slices.Equal(previous, after.Interfaces) {
			continue
		}
		removed, added := map[string]bool{}, map[string]bool{}
		for _, iface := range previous {
			removed[iface] = true
		}
		for _, iface := range after.Interfaces {
			if removed[iface] {
				delete(removed, iface)
			} else {
				added[iface] = true
			}
		}
		for _, iface := range sortedKeys(removed) {
			if next.Types[iface] == nil || next.Types[iface].Kind != ast.Interface {
				continue // Already covered by a type removal or kind change.
			}
			ch := domain.DiffChange{
				Code: "GQL_INTERFACE_IMPLEMENTATION_REMOVED", Path: name + ".implements." + iface,
				Direction: "operation", Severity: engine.DirectionalSeverity(mode, true),
				OldValue: iface, AffectedOperations: usage[name],
				Message: fmt.Sprintf("%s no longer implements %s, invalidating fragments between these types", name, iface),
			}
			if ch.Severity == domain.SeverityBreaking {
				ch.Suggestion = fmt.Sprintf("Keep %s implementing %s until callers migrate fragment spreads between these types.", name, iface)
			}
			*changes = append(*changes, ch)
		}
		for _, iface := range sortedKeys(added) {
			if !indexed {
				nextUsage, indexed = graphQLTypeUsage(next), true
			}
			ch := domain.DiffChange{
				Code: "GQL_INTERFACE_IMPLEMENTATION_ADDED", Path: name + ".implements." + iface,
				Direction: "operation", Severity: engine.DirectionalSeverity(mode, false),
				NewValue: iface, AffectedOperations: nextUsage[name],
				Message: fmt.Sprintf("%s now implements %s, allowing fragments between these types", name, iface),
			}
			if ch.Severity == domain.SeverityBreaking {
				ch.Suggestion = fmt.Sprintf("Deploy support for %s as a %s result on all servers before clients use these fragments.", name, iface)
			}
			*changes = append(*changes, ch)
		}
	}
}
