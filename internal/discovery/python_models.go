package discovery

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// pythonModels indexes Pydantic BaseModel definitions across files in one
// service for synthesized OpenAPI response schemas.
type pythonModels struct {
	modules map[string]map[string]*pyModelDef
}

type pyModelRef struct {
	module string
	name   string
}

type pyType struct {
	kind     string // "string", "integer", "number", "boolean", "array", "object", "ref", "any", "none"
	items    *pyType
	ref      pyModelRef
	nullable bool
}

type pyModelField struct {
	line           int
	decoderUnknown bool
	attr           string // Python attribute name (for subclass overrides)
	wireName       string // JSON property name (alias if specified, otherwise attr)
	typ            *pyType
	required       bool
	excluded       bool
}

type pyModelDef struct {
	line            int
	ambiguous       bool
	name            string
	module          string
	directBaseModel bool
	parent          pyModelRef
	hasParent       bool
	tainted         bool
	fields          []pyModelField
}

type synthesizedSchemas struct {
	responses map[string]*resolvedSchema // normalized "METHOD /path" -> response schema
	schemas   map[string]*resolvedModel  // component schema name -> resolved model
}

type resolvedModel struct {
	fields []resolvedField
}

type resolvedField struct {
	name     string
	schema   *resolvedSchema
	required bool
}

type resolvedSchema struct {
	kind     string // "string", "integer", "number", "boolean", "array", "object", "ref", "any"
	refName  string
	items    *resolvedSchema
	nullable bool
}

func pyLocalModule(file string) string {
	mod := strings.TrimSuffix(strings.TrimSuffix(file, ".py"), "/__init__")
	return "./" + path.Clean(mod)
}

func pyCleanModuleJoin(base, sub string) string {
	joined := base
	if sub != "" {
		joined = base + "/" + sub
	}
	if strings.HasPrefix(joined, "./") {
		return "./" + path.Clean(joined[2:])
	}
	return path.Clean(joined)
}

func (m *pythonModels) addModule(file string, defs map[string]*pyModelDef) {
	if len(defs) == 0 {
		return
	}
	if m.modules == nil {
		m.modules = map[string]map[string]*pyModelDef{}
	}
	add := func(key string) {
		if _, seen := m.modules[key]; seen {
			m.modules[key] = nil
		} else {
			m.modules[key] = defs
		}
	}
	mod := strings.TrimSuffix(strings.TrimSuffix(file, ".py"), "/__init__")
	add("./" + path.Clean(mod))
	for depth := 0; mod != "" && depth < 32; depth++ {
		add(mod)
		_, mod, _ = strings.Cut(mod, "/")
	}
}

func (m *pythonModels) lookup(ref pyModelRef) *pyModelDef {
	if m == nil || m.modules == nil || ref.module == "" || ref.name == "" {
		return nil
	}
	mod := m.modules[ref.module]
	if mod == nil {
		return nil
	}
	return mod[ref.name]
}

// Parse a Python type annotation token slice into a pyType using scope imports.
func parsePyType(file string, scope *pyScope, ts []jsToken) *pyType {
	return parsePyTypeDepth(file, scope, ts, 0)
}

func parsePyTypeDepth(file string, scope *pyScope, ts []jsToken, depth int) *pyType {
	if len(ts) == 0 || depth > 8 {
		return nil
	}
	// Strip surrounding parens if balanced.
	for len(ts) >= 2 && startsTokens(ts, "(") && startsTokens(ts[len(ts)-1:], ")") {
		if pyMatchingBracket(ts, 0) == len(ts)-1 {
			ts = ts[1 : len(ts)-1]
		} else {
			break
		}
	}
	if len(ts) == 0 {
		return nil
	}

	// Check top-level PEP 604 union: A | B
	if unionArms := pySplitTopLevel(ts, "|"); len(unionArms) > 1 {
		return parsePyUnionArms(file, scope, unionArms, depth+1)
	}

	// Forward reference string literal like "OrderOut"
	if len(ts) == 1 && ts[0].literal {
		val := strings.TrimSpace(ts[0].value)
		if jsName.MatchString(val) {
			return parsePyNamedType(file, scope, []jsToken{{value: val, line: ts[0].line}})
		}
		return nil
	}

	// Generic subscript: Name[Args...] or mod.Name[Args...]
	bracketIdx := -1
	for i, t := range ts {
		if t.literal || t.skipped {
			break
		}
		if t.value == "[" {
			bracketIdx = i
			break
		}
		if t.value != "." && !jsName.MatchString(t.value) {
			return nil
		}
	}
	if bracketIdx > 0 {
		if pyMatchingBracket(ts, bracketIdx) != len(ts)-1 {
			return nil
		}
		head := pyDottedTail(ts[:bracketIdx])
		inner := ts[bracketIdx+1 : len(ts)-1]
		args := pySplitTopLevel(inner, ",")
		switch head {
		case "Optional":
			if len(args) != 1 {
				return nil
			}
			t := parsePyTypeDepth(file, scope, args[0], depth+1)
			if t == nil {
				return nil
			}
			t.nullable = true
			return t
		case "Union":
			return parsePyUnionArms(file, scope, args, depth+1)
		case "Annotated":
			if len(args) < 1 {
				return nil
			}
			return parsePyTypeDepth(file, scope, args[0], depth+1)
		case "list", "List", "Sequence":
			if len(args) != 1 {
				return nil
			}
			elem := parsePyTypeDepth(file, scope, args[0], depth+1)
			if elem == nil {
				elem = &pyType{kind: "any"}
			}
			return &pyType{kind: "array", items: elem}
		case "dict", "Dict":
			return &pyType{kind: "object"}
		default:
			return nil
		}
	}

	return parsePyNamedType(file, scope, ts)
}

func parsePyUnionArms(file string, scope *pyScope, arms [][]jsToken, depth int) *pyType {
	if len(arms) != 2 {
		return nil
	}
	var nonNone []jsToken
	hasNone := false
	for _, arm := range arms {
		if len(arm) == 1 && !arm[0].literal && !arm[0].skipped && arm[0].value == "None" {
			hasNone = true
		} else {
			nonNone = arm
		}
	}
	if !hasNone || len(nonNone) == 0 {
		return nil
	}
	t := parsePyTypeDepth(file, scope, nonNone, depth+1)
	if t == nil {
		return nil
	}
	t.nullable = true
	return t
}

func pyDottedTail(ts []jsToken) string {
	if len(ts) == 0 {
		return ""
	}
	for i, t := range ts {
		if t.literal || t.skipped {
			return ""
		}
		if i%2 == 0 {
			if !jsName.MatchString(t.value) {
				return ""
			}
		} else if t.value != "." {
			return ""
		}
	}
	if len(ts)%2 == 0 {
		return ""
	}
	return ts[len(ts)-1].value
}

func parsePyNamedType(file string, scope *pyScope, ts []jsToken) *pyType {
	tail := pyDottedTail(ts)
	if tail == "" {
		return nil
	}
	switch tail {
	case "None":
		return &pyType{kind: "none"}
	case "str", "UUID", "datetime", "date", "EmailStr", "HttpUrl":
		return &pyType{kind: "string"}
	case "int":
		return &pyType{kind: "integer"}
	case "float", "Decimal":
		return &pyType{kind: "number"}
	case "bool":
		return &pyType{kind: "boolean"}
	case "list", "List", "Sequence":
		return &pyType{kind: "array", items: &pyType{kind: "any"}}
	case "dict", "Dict":
		return &pyType{kind: "object"}
	case "Any", "object", "bytes":
		return &pyType{kind: "any"}
	}
	// Resolve potential same-service BaseModel reference.
	ref, ok := resolvePySymbolRef(file, scope, ts)
	if !ok {
		return nil
	}
	return &pyType{kind: "ref", ref: ref}
}

func resolvePySymbolRef(file string, scope *pyScope, ts []jsToken) (pyModelRef, bool) {
	if len(ts) == 1 && !ts[0].literal && !ts[0].skipped && jsName.MatchString(ts[0].value) {
		if scope != nil {
			if b, found := scope.lookup(ts[0].value); found && b.module != "" && b.name != "" {
				return pyModelRef{module: pyCleanModuleJoin(b.module, ""), name: b.name}, true
			}
		}
		return pyModelRef{module: pyLocalModule(file), name: ts[0].value}, true
	}
	if len(ts) == 3 && !ts[0].literal && !ts[0].skipped && startsTokens(ts[1:], ".") &&
		!ts[2].literal && !ts[2].skipped && jsName.MatchString(ts[2].value) && scope != nil {
		if b, found := scope.lookup(ts[0].value); found && b.module != "" {
			return pyModelRef{module: pyCleanModuleJoin(b.module, b.name), name: ts[2].value}, true
		}
	}
	return pyModelRef{}, false
}

func pyMatchingBracket(ts []jsToken, open int) int {
	if open < 0 || open >= len(ts) || ts[open].literal || ts[open].skipped {
		return -1
	}
	openCh := ts[open].value
	var closeCh string
	switch openCh {
	case "[":
		closeCh = "]"
	case "(":
		closeCh = ")"
	case "{":
		closeCh = "}"
	default:
		return -1
	}
	depth := 0
	for i := open; i < len(ts); i++ {
		if ts[i].literal || ts[i].skipped {
			continue
		}
		switch ts[i].value {
		case openCh:
			depth++
		case closeCh:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func pySplitTopLevel(ts []jsToken, sep string) [][]jsToken {
	var parts [][]jsToken
	start, depth := 0, 0
	for i, t := range ts {
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth = max(0, depth-1)
		default:
			if depth == 0 && t.value == sep {
				parts = append(parts, ts[start:i])
				start = i + 1
			}
		}
	}
	if start < len(ts) {
		parts = append(parts, ts[start:])
	}
	return parts
}

func isPydanticBaseModelRef(scope *pyScope, base []jsToken) bool {
	if len(base) == 1 && !base[0].literal && !base[0].skipped {
		b, found := scope.lookup(base[0].value)
		if !found {
			return false
		}
		if (b.module == "pydantic" || b.module == "pydantic/main") && b.name == "BaseModel" {
			return true
		}
		if (b.module == "sqlmodel" || b.module == "sqlmodel/main") && b.name == "SQLModel" {
			return true
		}
		return false
	}
	if len(base) == 3 && !base[0].literal && !base[0].skipped && startsTokens(base[1:], ".") {
		b, found := scope.lookup(base[0].value)
		if !found || b.name != "" {
			return false
		}
		if (b.module == "pydantic" || b.module == "pydantic/main") && base[2].value == "BaseModel" {
			return true
		}
		if (b.module == "sqlmodel" || b.module == "sqlmodel/main") && base[2].value == "SQLModel" {
			return true
		}
	}
	return false
}

func pyImportStatement(scope *pyScope, ts []jsToken) {
	// Parse `import a.b [as alias], ...`
	for _, part := range jsCallParts(ts[1:]) {
		if len(part) == 0 {
			continue
		}
		asIdx := -1
		for i, t := range part {
			if !t.literal && !t.skipped && t.value == "as" {
				asIdx = i
				break
			}
		}
		var modTokens []jsToken
		var local string
		if asIdx > 0 && asIdx+1 == len(part)-1 && !part[asIdx+1].literal && !part[asIdx+1].skipped && jsName.MatchString(part[asIdx+1].value) {
			modTokens = part[:asIdx]
			local = part[asIdx+1].value
		} else if asIdx < 0 {
			modTokens = part
			if !part[0].literal && !part[0].skipped && jsName.MatchString(part[0].value) {
				local = part[0].value
			}
		}
		if local == "" || pyDottedTail(modTokens) == "" {
			continue
		}
		var sb strings.Builder
		for i, t := range modTokens {
			if i%2 == 0 {
				if i > 0 {
					sb.WriteByte('/')
				}
				sb.WriteString(t.value)
			}
		}
		scope.names[local] = pyBinding{module: sb.String()}
	}
}

func pyContainsAliasGenerator(ts []jsToken) bool {
	for _, t := range ts {
		if t.skipped {
			continue
		}
		if t.value == "alias_generator" {
			return true
		}
	}
	return false
}

func pyIsSerializerDecorator(ts []jsToken) bool {
	if len(ts) < 2 || !startsTokens(ts, "@") {
		return false
	}
	// Check `@model_serializer`, `@field_serializer`, `@pydantic.model_serializer`, etc.
	end := len(ts)
	for i := 1; i < len(ts); i++ {
		if !ts[i].literal && !ts[i].skipped && ts[i].value == "(" {
			end = i
			break
		}
	}
	tail := pyDottedTail(ts[1:end])
	return tail == "model_serializer" || tail == "field_serializer"
}

func pyIsEllipsis(ts []jsToken) bool {
	return len(ts) == 3 && startsTokens(ts, ".", ".", ".")
}

// Parse `Field(...)` / `pydantic.Field(...)` on a model field RHS.
// Returns (alias, required, excluded, ok). ok == false taints the model.
func pyParseFieldCall(defaultTokens []jsToken, defaultAttr string) (wireName string, required, excluded, ok bool) {
	wireName = defaultAttr
	if len(defaultTokens) == 0 {
		return wireName, true, false, true
	}
	if (len(defaultTokens) >= 3 && startsTokens(defaultTokens, "Relationship", "(")) ||
		(len(defaultTokens) >= 5 && startsTokens(defaultTokens, "sqlmodel", ".", "Relationship", "(")) {
		return wireName, false, true, true
	}
	callStart := -1
	if len(defaultTokens) >= 3 && startsTokens(defaultTokens, "Field", "(") {
		callStart = 1
	} else if len(defaultTokens) >= 5 &&
		(startsTokens(defaultTokens, "pydantic", ".", "Field", "(") || startsTokens(defaultTokens, "sqlmodel", ".", "Field", "(")) {
		callStart = 3
	}
	if callStart < 0 {
		// Regular default value like `= None`, `= 0`, `= ""`.
		return wireName, false, false, true
	}
	closeIdx := pyMatchingBracket(defaultTokens, callStart)
	if closeIdx != len(defaultTokens)-1 {
		return wireName, false, false, true
	}
	args := jsCallParts(defaultTokens[callStart+1 : closeIdx])
	hasDefault := false
	var aliasLit, serAliasLit string
	for idx, arg := range args {
		if len(arg) == 0 {
			continue
		}
		if !arg[0].literal && !arg[0].skipped && arg[0].value == "*" {
			// Unpacked kwargs into Field(**opts) could set alias/exclude dynamically.
			return "", false, false, false
		}
		if len(arg) >= 2 && !arg[0].literal && !arg[0].skipped && startsTokens(arg[1:], "=") {
			key := arg[0].value
			val := arg[2:]
			switch key {
			case "alias":
				if len(val) != 1 || !val[0].literal || val[0].value == "" {
					return "", false, false, false
				}
				aliasLit = val[0].value
			case "serialization_alias":
				if len(val) != 1 || !val[0].literal || val[0].value == "" {
					return "", false, false, false
				}
				serAliasLit = val[0].value
			case "exclude":
				if len(val) == 1 && !val[0].literal && !val[0].skipped && val[0].value == "True" {
					excluded = true
				} else if len(val) == 1 && !val[0].literal && !val[0].skipped && val[0].value == "False" {
					// explicitly not excluded
				} else {
					return "", false, false, false
				}
			case "default":
				if !pyIsEllipsis(val) {
					hasDefault = true
				}
			case "default_factory":
				hasDefault = true
			}
		} else if idx == 0 {
			if !pyIsEllipsis(arg) {
				hasDefault = true
			}
		}
	}
	if serAliasLit != "" {
		wireName = serAliasLit
	} else if aliasLit != "" {
		wireName = aliasLit
	}
	return wireName, !hasDefault, excluded, true
}

func (m *pythonModels) readFile(file, src string) {
	if !strings.Contains(src, "class ") {
		return
	}
	localMod := pyLocalModule(file)
	scope := &pyScope{names: map[string]pyBinding{}}
	defs := map[string]*pyModelDef{}

	var cur *pyModelDef
	classBodyIndent := 0
	inConfigClass := false
	configIndent := 0

	pythonStatements(src, func(ts []jsToken, indent int) {
		if len(ts) == 0 {
			return
		}
		if indent == 0 {
			cur = nil
			classBodyIndent = 0
			inConfigClass = false
			configIndent = 0

			if ts[0].literal || ts[0].skipped {
				return
			}
			switch ts[0].value {
			case "from":
				scope.fromImport(file, ts[1:])
				return
			case "import":
				pyImportStatement(scope, ts)
				return
			case "class":
				// class Name(Parent):
				if len(ts) < 6 || ts[1].literal || ts[1].skipped || !jsName.MatchString(ts[1].value) || !startsTokens(ts[2:], "(") {
					return
				}
				closeP := pyMatchingBracket(ts, 2)
				if closeP < 3 || closeP+1 >= len(ts) || !startsTokens(ts[closeP+1:], ":") {
					return
				}
				name := ts[1].value
				rawBases := pySplitTopLevel(ts[3:closeP], ",")
				var bases [][]jsToken
				for _, b := range rawBases {
					// Ignore Python class keyword arguments such as `table=True` in `class Item(SQLModel, table=True):`.
					if len(b) >= 3 && !b[0].literal && !b[0].skipped && jsName.MatchString(b[0].value) && startsTokens(b[1:], "=") {
						continue
					}
					bases = append(bases, b)
				}
				def := &pyModelDef{name: name, module: localMod, line: ts[1].line, ambiguous: defs[name] != nil}
				if len(bases) != 1 || len(bases[0]) == 0 {
					def.tainted = true
				} else if isPydanticBaseModelRef(scope, bases[0]) {
					def.directBaseModel = true
				} else if ref, ok := resolvePySymbolRef(file, scope, bases[0]); ok {
					def.parent = ref
					def.hasParent = true
				} else {
					def.tainted = true
				}
				defs[name] = def
				cur = def
				return
			}
			return
		}

		if cur == nil {
			return
		}
		if classBodyIndent == 0 {
			classBodyIndent = indent
		}
		if indent < classBodyIndent {
			cur = nil
			inConfigClass = false
			return
		}

		if inConfigClass {
			if indent > configIndent {
				if pyContainsAliasGenerator(ts) {
					cur.tainted = true
				}
				return
			}
			inConfigClass = false
		}

		if indent != classBodyIndent {
			return
		}
		if ts[0].literal || ts[0].skipped {
			return
		}

		// Decorators inside class body: @model_serializer, @field_serializer
		if ts[0].value == "@" {
			cur.ambiguous = true
			if pyIsSerializerDecorator(ts) {
				cur.tainted = true
			}
			return
		}

		// Nested `class Config:`
		if ts[0].value == "class" && len(ts) >= 3 && !ts[1].literal && ts[1].value == "Config" {
			inConfigClass = true
			configIndent = indent
			return
		}

		// Skip methods and pass
		tsNoAsync, _ := pySkipAsync(ts)
		if startsTokens(tsNoAsync, "def") || startsTokens(ts, "pass") {
			return
		}

		// model_config = ...
		if ts[0].value == "model_config" {
			if pyContainsAliasGenerator(ts) {
				cur.tainted = true
			}
			return
		}

		// Annotated field: `attr: Type [= default]`
		if len(ts) < 3 || !jsName.MatchString(ts[0].value) || !startsTokens(ts[1:], ":") {
			return
		}
		attr := ts[0].value
		if strings.HasPrefix(attr, "_") || attr == "model_config" {
			if attr == "model_config" && pyContainsAliasGenerator(ts) {
				cur.tainted = true
			}
			return
		}

		// Split type annotation and optional default on top-level `=`.
		eqIdx := -1
		depth := 0
		for i := 2; i < len(ts); i++ {
			if ts[i].literal || ts[i].skipped {
				continue
			}
			switch ts[i].value {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth = max(0, depth-1)
			case "=":
				if depth == 0 {
					eqIdx = i
				}
			}
			if eqIdx >= 0 {
				break
			}
		}

		var typeTokens, defaultTokens []jsToken
		if eqIdx >= 0 {
			typeTokens = ts[2:eqIdx]
			defaultTokens = ts[eqIdx+1:]
		} else {
			typeTokens = ts[2:]
		}
		if len(typeTokens) == 0 {
			return
		}

		// Skip ClassVar[...] / typing.ClassVar[...]
		if startsTokens(typeTokens, "ClassVar") || startsTokens(typeTokens, "typing", ".", "ClassVar") {
			return
		}

		wireName, required, excluded, ok := pyParseFieldCall(defaultTokens, attr)
		if !ok {
			cur.tainted = true
			return
		}
		if excluded {
			cur.fields = append(cur.fields, pyModelField{attr: attr, excluded: true})
			return
		}
		parsedType := parsePyType(file, scope, typeTokens)
		if parsedType == nil {
			parsedType = &pyType{kind: "any"}
		}
		// Serialization aliases do not establish which key a decoder
		// consumes. Only the simple Field(alias=...) case is resolved.
		unknown := false
		for i, token := range ts {
			if token.literal || token.skipped {
				continue
			}
			if token.value == "validation_alias" || token.value == "serialization_alias" ||
				token.value == "alias" && (eqIdx < 0 || i < eqIdx) {
				unknown = true
			}
		}
		cur.fields = append(cur.fields, pyModelField{
			line: ts[0].line, decoderUnknown: unknown,
			attr:     attr,
			wireName: wireName,
			typ:      parsedType,
			required: required,
		})
	})

	m.addModule(file, defs)
}

// Verify that def inherits from pydantic.BaseModel within max depth 4, without
// cycles or tainted ancestors. Returns the ancestor chain root-first.
func (m *pythonModels) verifiedChain(def *pyModelDef) ([]*pyModelDef, bool) {
	if def == nil {
		return nil, false
	}
	var chain []*pyModelDef
	visited := map[*pyModelDef]bool{}
	cur := def
	for depth := 1; cur != nil; depth++ {
		if depth > 4 || visited[cur] || cur.tainted {
			return nil, false
		}
		visited[cur] = true
		chain = append(chain, cur)
		if cur.directBaseModel {
			// Reverse to root-first order.
			for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
				chain[i], chain[j] = chain[j], chain[i]
			}
			return chain, true
		}
		if !cur.hasParent {
			return nil, false
		}
		cur = m.lookup(cur.parent)
	}
	return nil, false
}

func (m *pythonModels) mergedFields(def *pyModelDef) ([]pyModelField, bool) {
	chain, ok := m.verifiedChain(def)
	if !ok {
		return nil, false
	}
	byAttr := map[string]pyModelField{}
	var order []string
	for _, cls := range chain {
		for _, f := range cls.fields {
			if _, exists := byAttr[f.attr]; !exists {
				order = append(order, f.attr)
			}
			byAttr[f.attr] = f
		}
	}
	out := make([]pyModelField, 0, len(order))
	for _, attr := range order {
		f := byAttr[attr]
		if !f.excluded {
			out = append(out, f)
		}
	}
	return out, true
}

func (m *pythonModels) resolveSchemas(routes []string, routeModels map[string]*pyType) *synthesizedSchemas {
	if m == nil || len(m.modules) == 0 || len(routeModels) == 0 {
		return nil
	}
	// First collect all verified models referenced by routes (transitively).
	referenced := map[*pyModelDef]bool{}
	var collectType func(*pyType, int) bool
	collectType = func(t *pyType, depth int) bool {
		if t == nil || depth > 16 {
			return false
		}
		switch t.kind {
		case "array":
			return collectType(t.items, depth+1)
		case "ref":
			def := m.lookup(t.ref)
			fields, ok := m.mergedFields(def)
			if !ok {
				return false
			}
			if !referenced[def] {
				referenced[def] = true
				for _, f := range fields {
					if f.typ != nil {
						collectFieldRefs(f.typ, depth+1, m, referenced)
					}
				}
			}
			return true
		default:
			return false
		}
	}

	validRouteTypes := map[string]*pyType{}
	for _, r := range routes {
		parts := strings.SplitN(strings.TrimSpace(r), " ", 2)
		if len(parts) != 2 {
			continue
		}
		normKey := strings.ToUpper(parts[0]) + " " + normalizeRoutePath(parts[1])
		rt := routeModels[normKey]
		if rt == nil {
			continue
		}
		if collectType(rt, 0) {
			validRouteTypes[normKey] = rt
		}
	}
	if len(validRouteTypes) == 0 {
		return nil
	}

	// Assign deterministic OpenAPI component schema names.
	nameCounts := map[string]int{}
	for def := range referenced {
		nameCounts[def.name]++
	}
	schemaNames := map[*pyModelDef]string{}
	usedNames := map[string]bool{}
	defsList := make([]*pyModelDef, 0, len(referenced))
	for def := range referenced {
		defsList = append(defsList, def)
	}
	sort.Slice(defsList, func(i, j int) bool {
		if defsList[i].name != defsList[j].name {
			return defsList[i].name < defsList[j].name
		}
		return defsList[i].module < defsList[j].module
	})
	for _, def := range defsList {
		candidate := def.name
		if nameCounts[def.name] > 1 {
			prefix := strings.TrimPrefix(def.module, "./")
			prefix = strings.NewReplacer("/", "_", "-", "_", ".", "_").Replace(prefix)
			candidate = prefix + "_" + def.name
		}
		base := candidate
		for suffix := 2; usedNames[candidate]; suffix++ {
			candidate = fmt.Sprintf("%s_%d", base, suffix)
		}
		usedNames[candidate] = true
		schemaNames[def] = candidate
	}

	var toResolved func(*pyType, int) *resolvedSchema
	toResolved = func(t *pyType, depth int) *resolvedSchema {
		if t == nil || depth > 16 {
			return &resolvedSchema{kind: "any"}
		}
		switch t.kind {
		case "string", "integer", "number", "boolean", "object":
			return &resolvedSchema{kind: t.kind, nullable: t.nullable}
		case "array":
			return &resolvedSchema{kind: "array", items: toResolved(t.items, depth+1), nullable: t.nullable}
		case "ref":
			if def := m.lookup(t.ref); def != nil {
				if sname, ok := schemaNames[def]; ok {
					return &resolvedSchema{kind: "ref", refName: sname, nullable: t.nullable}
				}
			}
			return &resolvedSchema{kind: "any"}
		default:
			return &resolvedSchema{kind: "any"}
		}
	}

	out := &synthesizedSchemas{
		responses: make(map[string]*resolvedSchema, len(validRouteTypes)),
		schemas:   make(map[string]*resolvedModel, len(defsList)),
	}
	for _, def := range defsList {
		fields, ok := m.mergedFields(def)
		if !ok {
			continue
		}
		rm := &resolvedModel{fields: make([]resolvedField, 0, len(fields))}
		for _, f := range fields {
			rm.fields = append(rm.fields, resolvedField{
				name:     f.wireName,
				schema:   toResolved(f.typ, 0),
				required: f.required,
			})
		}
		sort.Slice(rm.fields, func(i, j int) bool { return rm.fields[i].name < rm.fields[j].name })
		out.schemas[schemaNames[def]] = rm
	}
	for key, rt := range validRouteTypes {
		out.responses[key] = toResolved(rt, 0)
	}
	return out
}

func collectFieldRefs(t *pyType, depth int, m *pythonModels, referenced map[*pyModelDef]bool) {
	if t == nil || depth > 16 {
		return
	}
	switch t.kind {
	case "array":
		collectFieldRefs(t.items, depth+1, m, referenced)
	case "ref":
		def := m.lookup(t.ref)
		fields, ok := m.mergedFields(def)
		if !ok || referenced[def] {
			return
		}
		referenced[def] = true
		for _, f := range fields {
			if f.typ != nil {
				collectFieldRefs(f.typ, depth+1, m, referenced)
			}
		}
	}
}
