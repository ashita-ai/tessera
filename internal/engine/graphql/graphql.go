package graphqlengine

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// Engine implements native GraphQL SDL parsing and directional AST compatibility diffing.
type Engine struct{}

// New returns a GraphQL ContractEngine.
func New() *Engine { return &Engine{} }

func (e *Engine) Protocol() domain.Protocol { return domain.ProtocolGraphQL }

func (e *Engine) Parse(rawSpec string) (*engine.ParsedSpec, error) {
	schema, err := gqlparser.LoadSchema(&ast.Source{Name: "schema.graphql", Input: rawSpec})
	if err != nil {
		return nil, fmt.Errorf("invalid GraphQL SDL: %w", err)
	}
	var ops []domain.Operation
	extractRoot := func(root *ast.Definition, method string) {
		if root == nil {
			return
		}
		for _, f := range root.Fields {
			if strings.HasPrefix(f.Name, "__") {
				continue
			}
			key := root.Name + "." + f.Name
			var args []string
			for _, a := range f.Arguments {
				args = append(args, a.Name)
			}
			var respFields []string
			if retType := schema.Types[f.Type.Name()]; retType != nil && retType.Kind == ast.Object {
				for _, rf := range retType.Fields {
					if !strings.HasPrefix(rf.Name, "__") {
						respFields = append(respFields, rf.Name)
					}
				}
			}
			sort.Strings(args)
			sort.Strings(respFields)
			ops = append(ops, domain.Operation{
				Key:            key,
				Method:         method,
				Path:           key,
				Summary:        f.Description,
				RequestFields:  args,
				ResponseFields: respFields,
			})
		}
	}
	extractRoot(schema.Query, "QUERY")
	extractRoot(schema.Mutation, "MUTATION")
	extractRoot(schema.Subscription, "SUBSCRIPTION")
	sort.Slice(ops, func(i, j int) bool { return ops[i].Key < ops[j].Key })

	return &engine.ParsedSpec{
		Protocol:   domain.ProtocolGraphQL,
		SpecHash:   engine.HashSpec(rawSpec),
		Operations: ops,
	}, nil
}

func (e *Engine) Diff(oldSpec, newSpec string, mode domain.CompatibilityMode) (*domain.DiffResult, error) {
	oldS, err := gqlparser.LoadSchema(&ast.Source{Name: "old.graphql", Input: oldSpec})
	if err != nil {
		return nil, fmt.Errorf("parse old graphql schema: %w", err)
	}
	newS, err := gqlparser.LoadSchema(&ast.Source{Name: "new.graphql", Input: newSpec})
	if err != nil {
		return nil, fmt.Errorf("parse new graphql schema: %w", err)
	}

	var changes []domain.DiffChange

	usage := graphQLTypeUsage(oldS)
	diffRoots(oldS, newS, mode, &changes)
	diffImplementations(oldS, newS, usage, mode, &changes)
	for _, name := range userTypeNames(oldS) {
		oldT := oldS.Types[name]
		isRoot := oldT == oldS.Query || oldT == oldS.Mutation || oldT == oldS.Subscription
		start := len(changes)
		newT, ok := newS.Types[name]
		if !ok {
			// The binding already accounts for every direct caller. Keep a
			// separate removal only if this type could be used elsewhere.
			if isRoot && slices.Equal(usage[name], rootOperations(oldT)) {
				continue
			}
			changes = append(changes, domain.DiffChange{
				Code:               "GQL_TYPE_REMOVED",
				AffectedOperations: usage[name],
				Path:               name,
				Direction:          "operation",
				Severity:           domain.SeverityBreaking,
				Message:            fmt.Sprintf("GraphQL type %s was removed", name),
			})
			continue
		}
		if oldT.Kind != newT.Kind {
			changes = append(changes, domain.DiffChange{
				Code:               "GQL_TYPE_KIND_CHANGED",
				AffectedOperations: usage[name],
				Path:               name,
				Direction:          "operation",
				Severity:           domain.SeverityBreaking,
				OldValue:           string(oldT.Kind),
				NewValue:           string(newT.Kind),
				Message:            fmt.Sprintf("GraphQL type %s kind changed from %s to %s", name, oldT.Kind, newT.Kind),
			})
			continue
		}
		switch oldT.Kind {
		case ast.Object, ast.Interface:
			diffObjectFields(oldT, newT, isRoot, mode, &changes)
		case ast.InputObject:
			diffOneOfInput(oldT, newT, mode, usage, &changes)
			diffInputFields(oldT, newT, mode, &changes)
		case ast.Enum:
			diffEnumValues(oldT, newT, &changes)
		case ast.Union:
			members := make(map[string]bool, len(newT.Types))
			for _, member := range newT.Types {
				members[member] = true
			}
			for _, member := range oldT.Types {
				if !members[member] {
					changes = append(changes, domain.DiffChange{
						Code: "GQL_UNION_MEMBER_REMOVED", Path: name + "." + member, Direction: "operation",
						Severity: domain.SeverityBreaking, Message: fmt.Sprintf("Union %s no longer includes %s, invalidating fragments on that type", name, member),
					})
				}
			}
		}
		usage.Scope(name, changes[start:])
	}

	newUsage := graphQLTypeUsage(newS)
	for _, name := range userTypeNames(newS) {
		if _, ok := oldS.Types[name]; !ok {
			changes = append(changes, domain.DiffChange{
				AffectedOperations: newUsage[name],
				Code:               "GQL_TYPE_ADDED",
				Path:               name,
				Direction:          "operation",
				Severity:           domain.SeverityInfo,
				Message:            fmt.Sprintf("GraphQL type %s was added", name),
			})
		}
	}

	return engine.FinalizeDiff(domain.ProtocolGraphQL, mode, changes), nil
}

// GraphQL roots are individual fields. A query can also reach a type
// through nested inputs, field arguments or fragments on a possible result.
func graphQLTypeUsage(schema *ast.Schema) engine.TypeUsage {
	roots, refs := map[string][]string{}, map[string][]string{}
	for name, def := range schema.Types {
		if def.BuiltIn || strings.HasPrefix(name, "__") {
			continue
		}
		for _, field := range def.Fields {
			if strings.HasPrefix(field.Name, "__") {
				continue
			}
			types := []string{field.Type.Name()}
			for _, arg := range field.Arguments {
				types = append(types, arg.Type.Name())
			}
			refs[name] = append(refs[name], types...)
			if def == schema.Query || def == schema.Mutation || def == schema.Subscription {
				roots[name+"."+field.Name] = types
			}
		}
		if def.IsAbstractType() {
			for _, member := range schema.GetPossibleTypes(def) {
				refs[name] = append(refs[name], member.Name)
			}
		}
	}
	usage := engine.IndexTypeUsage(roots, refs)
	// Directive inputs can occur on queries independently of the root
	// signature. Preserve the wide fallback for their reachable input types.
	var directiveInputs []string
	for _, directive := range schema.Directives {
		for _, arg := range directive.Arguments {
			directiveInputs = append(directiveInputs, arg.Type.Name())
		}
	}
	global := engine.IndexTypeUsage(map[string][]string{"directives": directiveInputs}, refs)
	if usage == nil || global == nil {
		return nil
	}
	// A root can also be returned by a field. Include both direct calls
	// and nested uses when the root type itself disappears.
	for _, root := range []*ast.Definition{schema.Query, schema.Mutation, schema.Subscription} {
		if root != nil {
			ops := append(usage[root.Name], rootOperations(root)...)
			slices.Sort(ops)
			usage[root.Name] = slices.Compact(ops)
		}
	}
	for name, def := range schema.Types {
		// An abstract type may also appear as a fragment on a concrete
		// object, without a direct reference in a field signature.
		if global[name] != nil || def.IsAbstractType() {
			// Distinguish possible use on any operation from no use at all.
			usage[name] = nil
		}
	}
	return usage
}

func diffObjectFields(oldT, newT *ast.Definition, isRoot bool, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	oldFields := fieldMap(oldT.Fields)
	newFields := fieldMap(newT.Fields)

	for _, fname := range sortedKeys(oldFields) {
		of := oldFields[fname]
		path := oldT.Name + "." + fname
		opKey := ""
		if isRoot {
			opKey = path
		}
		nf, ok := newFields[fname]
		if !ok {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GQL_FIELD_REMOVED",
				Operation: opKey,
				Path:      path,
				FieldPath: fname,
				Direction: "response",
				Severity:  engine.DirectionalSeverity(mode, true),
				Message:   fmt.Sprintf("Field %s was removed", path),
			})
			continue
		}
		// Covariant output type check: non-null -> nullable or base type change is breaking.
		if !outputTypeCompatible(of.Type, nf.Type) {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GQL_FIELD_TYPE_CHANGED",
				Operation: opKey,
				Path:      path,
				FieldPath: fname,
				Direction: "response",
				Severity:  domain.SeverityBreaking,
				OldValue:  of.Type.String(),
				NewValue:  nf.Type.String(),
				Message:   fmt.Sprintf("Field %s return type changed incompatibly from %s to %s", path, of.Type.String(), nf.Type.String()),
			})
		}
		// Arguments (contravariant)
		diffArguments(path, opKey, of.Arguments, nf.Arguments, mode, changes)
	}
	for _, fname := range sortedKeys(newFields) {
		if _, ok := oldFields[fname]; !ok {
			path := newT.Name + "." + fname
			opKey := ""
			if isRoot {
				opKey = path
			}
			*changes = append(*changes, domain.DiffChange{
				Code:      "GQL_FIELD_ADDED",
				Operation: opKey,
				Path:      path,
				FieldPath: fname,
				Direction: "response",
				Severity:  engine.DirectionalSeverity(mode, false),
				Message:   fmt.Sprintf("Field %s was added", path),
			})
		}
	}
}

func diffArguments(fieldPath, opKey string, oldArgs, newArgs ast.ArgumentDefinitionList, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	om := map[string]*ast.ArgumentDefinition{}
	for _, a := range oldArgs {
		om[a.Name] = a
	}
	nm := map[string]*ast.ArgumentDefinition{}
	for _, a := range newArgs {
		nm[a.Name] = a
	}
	for _, name := range sortedKeys(om) {
		oa := om[name]
		na, ok := nm[name]
		if !ok {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GQL_ARG_REMOVED",
				Operation: opKey,
				Path:      fieldPath + "(" + name + ")",
				Direction: "request",
				Severity:  domain.SeverityBreaking,
				Message:   fmt.Sprintf("Argument %s removed from %s", name, fieldPath),
			})
			continue
		}
		if oa.DefaultValue != nil && na.DefaultValue == nil && na.Type.NonNull && oa.Type.NonNull {
			*changes = append(*changes, domain.DiffChange{
				Code: "GQL_ARG_DEFAULT_REMOVED", Operation: opKey,
				Path: fieldPath + "(" + name + ")", Direction: "request",
				Severity: domain.SeverityBreaking,
				Message:  fmt.Sprintf("Argument %s on %s can no longer be omitted", name, fieldPath),
			})
		}
		if !inputTypeCompatible(oa.Type, na.Type) {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GQL_ARG_TYPE_CHANGED",
				Operation: opKey,
				Path:      fieldPath + "(" + name + ")",
				Direction: "request",
				Severity:  domain.SeverityBreaking,
				OldValue:  oa.Type.String(),
				NewValue:  na.Type.String(),
				Message:   fmt.Sprintf("Argument %s on %s changed incompatibly from %s to %s", name, fieldPath, oa.Type.String(), na.Type.String()),
			})
		}
	}
	for _, name := range sortedKeys(nm) {
		if _, existed := om[name]; !existed {
			na := nm[name]
			if na.Type.NonNull && na.DefaultValue == nil {
				*changes = append(*changes, domain.DiffChange{
					Code:      "GQL_ARG_ADDED_REQUIRED",
					Operation: opKey,
					Path:      fieldPath + "(" + name + ")",
					Direction: "request",
					Severity:  domain.SeverityBreaking,
					NewValue:  na.Type.String(),
					Message:   fmt.Sprintf("Required argument %s (%s) added to %s", name, na.Type.String(), fieldPath),
				})
			} else {
				*changes = append(*changes, domain.DiffChange{
					Code: "GQL_ARG_ADDED_OPTIONAL", Operation: opKey, Path: fieldPath + "(" + name + ")",
					Direction: "request", Severity: engine.DirectionalSeverity(mode, false), NewValue: na.Type.String(),
					Message: fmt.Sprintf("Added optional argument %s to %s. Older servers reject requests that supply it.", name, fieldPath),
				})
			}
		}
	}
}

// @oneOf constrains the whole input object even when every field keeps
// its nullable type. Removing it matters for new clients on older servers.
func diffOneOfInput(oldT, newT *ast.Definition, mode domain.CompatibilityMode, usage engine.TypeUsage, changes *[]domain.DiffChange) {
	before := oldT.Directives.ForName("oneOf") != nil
	after := newT.Directives.ForName("oneOf") != nil
	if before == after {
		return
	}
	ch := domain.DiffChange{Path: oldT.Name, Direction: "request", Severity: engine.DirectionalSeverity(mode, after)}
	if _, reachable := usage[oldT.Name]; usage != nil && !reachable {
		ch.Severity = domain.SeverityInfo
	}
	if after {
		ch.Code, ch.NewValue = "GQL_INPUT_ONEOF_ADDED", "@oneOf"
		ch.Message = fmt.Sprintf("Input %s now uses @oneOf and requires exactly one field with a non-null value", oldT.Name)
	} else {
		ch.Code, ch.OldValue = "GQL_INPUT_ONEOF_REMOVED", "@oneOf"
		ch.Message = fmt.Sprintf("Input %s no longer uses @oneOf. Older servers still require exactly one non-null field.", oldT.Name)
	}
	*changes = append(*changes, ch)
}

func diffInputFields(oldT, newT *ast.Definition, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	of := fieldMap(oldT.Fields)
	nf := fieldMap(newT.Fields)
	for _, name := range sortedKeys(of) {
		f, ok := nf[name]
		if !ok {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GQL_INPUT_FIELD_REMOVED",
				Path:      oldT.Name + "." + name,
				Direction: "request",
				Severity:  domain.SeverityBreaking,
				Message:   fmt.Sprintf("Input field %s.%s was removed", oldT.Name, name),
			})
			continue
		}
		if of[name].DefaultValue != nil && f.DefaultValue == nil && f.Type.NonNull && of[name].Type.NonNull {
			*changes = append(*changes, domain.DiffChange{
				Code: "GQL_INPUT_FIELD_DEFAULT_REMOVED",
				Path: oldT.Name + "." + name, Direction: "request",
				Severity: domain.SeverityBreaking,
				Message:  fmt.Sprintf("Input field %s.%s can no longer be omitted", oldT.Name, name),
			})
		}
		if !inputTypeCompatible(of[name].Type, f.Type) {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GQL_INPUT_FIELD_TYPE_CHANGED",
				Path:      oldT.Name + "." + name,
				Direction: "request",
				Severity:  domain.SeverityBreaking,
				OldValue:  of[name].Type.String(),
				NewValue:  f.Type.String(),
				Message:   fmt.Sprintf("Input field %s.%s changed incompatibly from %s to %s", oldT.Name, name, of[name].Type.String(), f.Type.String()),
			})
		}
	}
	for _, name := range sortedKeys(nf) {
		if _, existed := of[name]; !existed {
			f := nf[name]
			if f.Type.NonNull && f.DefaultValue == nil {
				*changes = append(*changes, domain.DiffChange{
					Code:      "GQL_INPUT_FIELD_ADDED_REQUIRED",
					Path:      newT.Name + "." + name,
					Direction: "request",
					Severity:  domain.SeverityBreaking,
					NewValue:  f.Type.String(),
					Message:   fmt.Sprintf("Required input field %s.%s (%s) was added", newT.Name, name, f.Type.String()),
				})
			} else {
				*changes = append(*changes, domain.DiffChange{
					Code: "GQL_INPUT_FIELD_ADDED_OPTIONAL", Path: newT.Name + "." + name,
					Direction: "request", Severity: engine.DirectionalSeverity(mode, false), NewValue: f.Type.String(),
					Message: fmt.Sprintf("Added optional input field %s.%s. Older servers reject requests that supply it.", newT.Name, name),
				})
			}
		}
	}
}

func diffEnumValues(oldT, newT *ast.Definition, changes *[]domain.DiffChange) {
	oldVals := map[string]bool{}
	for _, v := range oldT.EnumValues {
		oldVals[v.Name] = true
	}
	newVals := map[string]bool{}
	for _, v := range newT.EnumValues {
		newVals[v.Name] = true
	}
	for _, v := range sortedKeys(oldVals) {
		if !newVals[v] {
			*changes = append(*changes, domain.DiffChange{
				Code:      "GQL_ENUM_VALUE_REMOVED",
				Path:      oldT.Name + "." + v,
				Direction: "operation",
				Severity:  domain.SeverityBreaking,
				OldValue:  v,
				Message:   fmt.Sprintf("Enum value %s.%s was removed", oldT.Name, v),
			})
		}
	}
}

// Covariant output check: T -> T! is safe; T! -> T is breaking.
func outputTypeCompatible(oldT, newT *ast.Type) bool {
	if oldT == nil || newT == nil {
		return oldT == newT
	}
	if oldT.NonNull && !newT.NonNull {
		return false
	}
	if oldT.Elem != nil || newT.Elem != nil {
		if oldT.Elem == nil || newT.Elem == nil {
			return false
		}
		return outputTypeCompatible(oldT.Elem, newT.Elem)
	}
	return oldT.NamedType == newT.NamedType
}

// Contravariant input check: T! -> T (relaxing to nullable) is safe; T -> T! (making required) is breaking.
func inputTypeCompatible(oldT, newT *ast.Type) bool {
	if oldT == nil || newT == nil {
		return oldT == newT
	}
	if !oldT.NonNull && newT.NonNull {
		return false
	}
	if oldT.Elem != nil || newT.Elem != nil {
		if oldT.Elem == nil || newT.Elem == nil {
			return false
		}
		return inputTypeCompatible(oldT.Elem, newT.Elem)
	}
	return oldT.NamedType == newT.NamedType
}

func userTypeNames(s *ast.Schema) []string {
	var names []string
	for name, def := range s.Types {
		if def.BuiltIn || strings.HasPrefix(name, "__") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func fieldMap(list ast.FieldList) map[string]*ast.FieldDefinition {
	out := map[string]*ast.FieldDefinition{}
	for _, f := range list {
		if !strings.HasPrefix(f.Name, "__") {
			out[f.Name] = f
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
