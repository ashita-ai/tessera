package discovery

import (
	"fmt"
	"go/ast"
	"go/token"
	"regexp"
	"strconv"
)

var responseMapKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// Keep only literal top-level keys and physical locations. Values and
// arbitrary map contents must never enter review or notification output.
type responseMap struct {
	location string
	keys     map[string]string
}

func literalResponseMap(fset *token.FileSet, expr ast.Expr) *responseMap {
	lit, ok := expr.(*ast.CompositeLit)
	if !ok || len(lit.Elts) > 128 {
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
	location := func(n ast.Node) string {
		pos := fset.PositionFor(n.Pos(), false)
		return fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
	}
	m := &responseMap{location: location(lit), keys: map[string]string{}}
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
		m.keys[name] = location(k)
	}
	return m
}

func responseOK(x ast.Expr, imports map[string]string) bool {
	status, lit := x.(*ast.BasicLit)
	return lit && status.Value == "200" || fromPackage(x, imports, "net/http", "StatusOK")
}

// Resolve one writer helper, with an optional forwarded HTTP status. The
// status and payload must refer to the same call. Never join separate paths.
func (fn *responseFunc) mapAt(call writerCall) *responseMap {
	if fn.statusParam > 0 && (fn.statusParam > len(call.args) || !call.args[fn.statusParam-1].okStatus) {
		return nil
	}
	if fn.payloadParam > 0 && fn.payloadParam <= len(call.args) {
		return call.args[fn.payloadParam-1].literal
	}
	return fn.literal
}

// GoResponseKey identifies a literal top-level map key and its JSON encoder.
type GoResponseKey struct {
	Field    string `json:"field"`
	Location string `json:"location"`
	Encode   string `json:"encode"`
}

func (r *AutoDetectResult) GoResponseKeys(service, route string) []GoResponseKey {
	return r.envelopes[service][route].responseKeys()
}

func (env responseEnvelope) responseKeys() []GoResponseKey {
	if env.literal == nil {
		return nil
	}
	var keys []GoResponseKey
	for _, key := range sortedKeys(env.literal.keys) {
		keys = append(keys, GoResponseKey{Field: key, Location: env.literal.keys[key], Encode: env.location})
	}
	return keys
}
