package discovery

import (
	"go/ast"
	"go/token"
	"regexp"
	"strconv"
)

var responseMapKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// Keep only literal top-level keys and physical locations. Values and
// arbitrary map contents must never enter review or notification output.
type responseMap struct {
	declared bool
	optional map[string]bool
	location string
	keys     map[string]string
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
	return literalMapKeys(fset, lit)
}

func literalMapKeys(fset *token.FileSet, lit *ast.CompositeLit) *responseMap {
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
	k := GoResponseKey{Field: key, Location: env.literal.keys[key], Encode: env.location}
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
