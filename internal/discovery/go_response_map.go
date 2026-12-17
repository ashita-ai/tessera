package discovery

import (
	"go/ast"
	"go/token"
	"regexp"
	"strconv"
)

var responseMapKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// Keep only top-level keys, JSON types and physical locations. Values and
// arbitrary map contents must never enter review or notification output.
type responseMap struct {
	declared  bool
	optional  map[string]bool
	location  string
	keys      map[string]string
	jsonTypes map[string]string
}

func literalResponseMap(fset *token.FileSet, expr ast.Expr) *responseMap {
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	typ, ok := lit.Type.(*ast.MapType)
	if !ok {
		return nil
	}
	key, ok := typ.Key.(*ast.Ident)
	if !ok || key.Name != "string" || key.Obj != nil {
		return nil
	}
	// Named element types can define their own JSON encoding even for
	// untyped constants. Restrict inference to plain interface values.
	return literalMapKeys(fset, lit, emptyInterface(typ.Value))
}

func emptyInterface(expr ast.Expr) bool {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return x.Name == "any" && x.Obj == nil
	case *ast.InterfaceType:
		return x.Methods.NumFields() == 0
	}
	return false
}

// literalJSONType describes the outer JSON token only. Leave computations,
// typed conversions and custom marshalers to a real request.
func literalJSONType(expr ast.Expr) string {
	switch x := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		switch x.Kind {
		case token.STRING:
			return "string"
		case token.INT, token.FLOAT, token.CHAR:
			return "number"
		}
	case *ast.UnaryExpr:
		if x.Op == token.ADD || x.Op == token.SUB {
			if lit, ok := ast.Unparen(x.X).(*ast.BasicLit); ok && literalJSONType(lit) == "number" {
				return "number"
			}
		}
	case *ast.Ident:
		if x.Obj == nil {
			switch x.Name {
			case "true", "false":
				return "boolean"
			case "nil":
				return "null"
			}
		}
	case *ast.CompositeLit:
		switch t := x.Type.(type) {
		case *ast.MapType:
			return "object"
		case *ast.ArrayType:
			if t.Len != nil || emptyInterface(t.Elt) {
				return "array"
			}
			// Byte slices encode as base64 strings. An unknown named
			// element could also have underlying type uint8.
			if id, ok := ast.Unparen(t.Elt).(*ast.Ident); ok && id.Obj == nil {
				switch id.Name {
				case "byte", "uint8":
					return "string"
				case "string", "bool", "int", "float64":
					return "array"
				}
			}
		}
	}
	return ""
}

func literalMapKeys(fset *token.FileSet, lit *ast.CompositeLit, inferTypes bool) *responseMap {
	if len(lit.Elts) > 128 {
		return nil
	}
	m := &responseMap{location: goResponseLocation(fset, lit), keys: map[string]string{}}
	for _, elt := range lit.Elts {
		pair, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		k, ok := pair.Key.(*ast.BasicLit)
		if !ok || k.Kind != token.STRING {
			return nil
		}
		name, err := strconv.Unquote(k.Value)
		if err != nil || m.keys[name] != "" || !responseMapKey.MatchString(name) {
			return nil
		}
		m.keys[name] = goResponseLocation(fset, k)
		if inferTypes {
			if typ := literalJSONType(pair.Value); typ != "" {
				if m.jsonTypes == nil {
					m.jsonTypes = make(map[string]string)
				}
				m.jsonTypes[name] = typ
			}
		}
	}
	return m
}

func responseOK(x ast.Expr, imports map[string]string) bool {
	status, lit := x.(*ast.BasicLit)
	return lit && status.Value == "200" || fromPackage(x, imports, "net/http", "StatusOK")
}

// Resolve one writer helper, with an optional forwarded HTTP status. The
// status and payload must refer to the same call. Never join separate paths.
func (g *goResponses) mapAt(fn *responseFunc, call writerCall) *responseMap {
	if fn.statusParam > 0 && (fn.statusParam > len(call.args) || !call.args[fn.statusParam-1].okStatus) {
		return nil
	}
	m, typed := fn.literal, fn.typed
	if fn.payloadParam > 0 && fn.payloadParam <= len(call.args) {
		value := call.args[fn.payloadParam-1]
		m, typed = value.literal, value.typed
	}
	if m != nil {
		return m
	}
	return g.structKeys(typed)
}

// GoResponseKey identifies a literal map key or declared struct field and its JSON encoder.
type GoResponseKey struct {
	JSONType string `json:"json_type,omitempty"`
	Declared bool   `json:"declared,omitempty"`
	Optional bool   `json:"optional,omitempty"`
	Writer   string `json:"writer,omitempty"`
	Field    string `json:"field"`
	Location string `json:"location"`
	Encode   string `json:"encode"`
}

func (r *AutoDetectResult) GoResponseKeys(service, route string) []GoResponseKey {
	return r.envelopes[service][route].responseKeys()
}

func (env responseEnvelope) responseKey(key string) GoResponseKey {
	k := GoResponseKey{Field: key, Location: env.literal.keys[key], Encode: env.location, JSONType: env.literal.jsonTypes[key]}
	if env.literal.declared {
		k.Declared = true
		k.Optional = env.literal.optional[key]
		k.Writer = env.caller
	}
	return k
}

func (env responseEnvelope) responseKeys() []GoResponseKey {
	if env.literal == nil {
		return nil
	}
	var keys []GoResponseKey
	for _, key := range sortedKeys(env.literal.keys) {
		keys = append(keys, env.responseKey(key))
	}
	return keys
}
