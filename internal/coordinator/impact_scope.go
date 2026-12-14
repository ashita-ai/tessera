package coordinator

import (
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// An operation key can be shared by several active interfaces. Use a unique
// owner only for inference. An explicit scope is checked against that
// interface's own contract, including for ambiguous keys.
type operationScope struct{ iface, key string }

type activeOperations struct {
	routes      map[string]domain.Operation
	byInterface map[string]map[string]domain.Operation
	uniqueOwner map[string]string
	fields      map[operationScope]responseFields
}

func newActiveOperations() *activeOperations {
	return &activeOperations{
		routes:      make(map[string]domain.Operation),
		byInterface: make(map[string]map[string]domain.Operation),
		uniqueOwner: make(map[string]string),
		fields:      make(map[operationScope]responseFields),
	}
}

// Only transfer a declaration's projection to inferred calls when it
// resolves for every interface those calls could refer to. Operation-wide
// wildcards are checked separately against each breaking endpoint.
func (a *activeOperations) validDeclaration(dep domain.ServiceDependency) bool {
	if !a.contains(dep.InterfaceID, dep.OperationKey) {
		return false
	}
	if dep.OperationKey == "*" || len(dep.UsedFields) == 0 {
		return true
	}
	if dep.InterfaceID != "" {
		return a.recognizes(operationScope{dep.InterfaceID, dep.OperationKey}, dep.UsedFields)
	}
	for iface, ops := range a.byInterface {
		if _, ok := ops[dep.OperationKey]; ok && !a.recognizes(operationScope{iface, dep.OperationKey}, dep.UsedFields) {
			return false
		}
	}
	return true
}

func (a *activeOperations) add(iface string, ops []domain.Operation) {
	local := make(map[string]domain.Operation, len(ops))
	a.byInterface[iface] = local
	for _, op := range ops {
		local[op.Key] = op
		a.routes[op.Key] = op
		if previous, seen := a.uniqueOwner[op.Key]; seen && previous != iface {
			a.uniqueOwner[op.Key] = ""
		} else {
			a.uniqueOwner[op.Key] = iface
		}
	}
}

func (a *activeOperations) routesFor(iface string) map[string]domain.Operation {
	if iface == "" {
		return a.routes
	}
	return a.byInterface[iface]
}

func (a *activeOperations) contains(iface, key string) bool {
	routes := a.routesFor(iface)
	if key == "*" {
		return routes != nil
	}
	_, ok := routes[key]
	return ok
}

// Build field indexes only for operations with projected consumers. A
// partial match is insufficient: an unknown child may be a misspelling of
// the very field being removed. Legacy contracts may lack field metadata.
func (a *activeOperations) recognizes(scope operationScope, fields []string) bool {
	if len(fields) == 0 {
		return true
	}
	if scope.iface == "" {
		return false
	}
	index, exists := a.fields[scope]
	if !exists {
		op := a.byInterface[scope.iface][scope.key]
		index = indexResponseFields(op.ResponseFields)
		a.fields[scope] = index
	}
	for _, field := range fields {
		if !index.contains(field) {
			return false
		}
	}
	return true
}

type responseFields struct {
	names, patterns []string
}

func indexResponseFields(fields []string) responseFields {
	index := responseFields{names: make([]string, 0, len(fields))}
	for _, field := range fields {
		path := strings.ToLower(normalizeField(field))
		index.names = append(index.names, path)
		if strings.Contains(path, "*") {
			index.patterns = append(index.patterns, path)
		}
	}
	slices.Sort(index.names)
	return index
}

func (r responseFields) contains(field string) bool {
	path := strings.ToLower(normalizeField(field))
	if path == "" || strings.HasPrefix(path, ".") || strings.HasSuffix(path, ".") || strings.Contains(path, "..") {
		return false
	}
	if _, ok := slices.BinarySearch(r.names, path); ok {
		return true
	}
	// Earlier catalogs may only list leaves. A projection on a parent
	// covers all documented children, but not the other way around.
	prefix := path + "."
	if i, _ := slices.BinarySearch(r.names, prefix); i < len(r.names) && strings.HasPrefix(r.names[i], prefix) {
		return true
	}
	// A wildcard on either side represents one dictionary key.
	patterns := r.patterns
	if strings.Contains(path, "*") {
		patterns = r.names
	}
	depth := strings.Count(path, ".")
	for _, other := range patterns {
		if strings.Count(other, ".") >= depth && fieldPathsOverlap(path, other, nil) {
			return true
		}
	}
	return false
}
