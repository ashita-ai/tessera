package discovery

import (
	"go/ast"
	"go/token"
	"regexp"
	"strings"
)

type responseType struct {
	name  string
	slice bool
}

func localTypeName(x ast.Expr) string {
	if ptr, ok := x.(*ast.StarExpr); ok {
		x = ptr.X
	}
	if id, ok := x.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// A selector on a controller received from another package must not resolve
// to a similarly named local handler. Keep only explicit local types and
// direct constructors, whose signatures may occur later in the scan.
func localReceiver(obj *ast.Object) (receiver, factory string) {
	var init ast.Expr
	switch d := obj.Decl.(type) {
	case *ast.Field:
		return localTypeName(d.Type), ""
	case *ast.ValueSpec:
		if d.Type != nil {
			return localTypeName(d.Type), ""
		}
		if len(d.Values) == 1 && d.Names[0].Obj == obj {
			init = d.Values[0]
		}
	case *ast.AssignStmt:
		if len(d.Rhs) == 1 {
			if id, ok := d.Lhs[0].(*ast.Ident); ok && id.Obj == obj {
				init = d.Rhs[0]
			}
		}
	}
	if addr, ok := init.(*ast.UnaryExpr); ok && addr.Op == token.AND {
		init = addr.X
	}
	switch v := init.(type) {
	case *ast.CompositeLit:
		return localTypeName(v.Type), ""
	case *ast.CallExpr:
		if id, ok := v.Fun.(*ast.Ident); ok {
			if id.Name == "new" && id.Obj == nil && len(v.Args) == 1 {
				return localTypeName(v.Args[0]), ""
			}
			if localFunction(id) {
				return "", id.Name
			}
		}
	}
	return "", ""
}

// A value may travel from a direct slice expression or a local function's
// first result through one writer parameter to a JSON field. No AST nodes
// escape the file walk.
type responseValue struct {
	typed       *structPayload
	statusParam int
	literal     *responseMap
	okStatus    bool
	slice       bool
	result      string
	parameter   int // one-based, zero when not forwarded
}

type responseValues map[*ast.Object]responseValue

// Struct declarations and receiver methods may live apart from the
// registered handler, without HTTP imports or explicit JSON tags.
var reGoSliceResult = regexp.MustCompile(`\)\s*\(?\s*(?:\w+\s+)?\[\]`)

func hasGoResponseSignals(content string) bool {
	return strings.Contains(content, "type ") || strings.Contains(content, "func (") || strings.Contains(content, "json:") || strings.Contains(content, "MarshalJSON") ||
		strings.Contains(content, "MarshalText") || strings.Contains(content, "[]") && reGoSliceResult.MatchString(content)
}

func responseSlice(x ast.Expr) bool {
	a, ok := x.(*ast.ArrayType)
	if !ok || a.Len != nil {
		return false
	}
	// encoding/json treats byte slices as base64 strings.
	if id, ok := a.Elt.(*ast.Ident); ok && (id.Name == "byte" || id.Name == "uint8") {
		return false
	}
	return true
}

func untypedPayload(x ast.Expr) bool {
	switch t := x.(type) {
	case *ast.Ident:
		return t.Name == "any"
	case *ast.InterfaceType:
		return len(t.Methods.List) == 0
	}
	return false
}

func responseParams(fn *ast.FuncDecl) responseValues {
	values := responseValues{}
	index := 0
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			index++
			if untypedPayload(field.Type) {
				values[name.Obj] = responseValue{parameter: index}
			} else if t, ok := field.Type.(*ast.Ident); ok && t.Name == "int" && name.Obj != nil {
				values[name.Obj] = responseValue{statusParam: index}
			} else if responseSlice(field.Type) {
				values[name.Obj] = responseValue{slice: true}
			}
		}
	}
	return values
}

func localFunction(id *ast.Ident) bool {
	// The parser leaves a same-package declaration in another file
	// unresolved. An explicitly bound local variable is not that function.
	return id.Obj == nil || id.Obj.Kind == ast.Fun
}

func (v responseValues) source(x ast.Expr) responseValue {
	switch rhs := x.(type) {
	case *ast.Ident:
		if rhs.Obj != nil {
			return v[rhs.Obj]
		}
	case *ast.CompositeLit:
		return responseValue{slice: responseSlice(rhs.Type)}
	case *ast.CallExpr:
		if id, ok := rhs.Fun.(*ast.Ident); ok && localFunction(id) {
			return responseValue{result: id.Name}
		}
	}
	return responseValue{}
}

// A branch can invalidate evidence but cannot establish the value at the
// writer call. Only take the first result of an unconditional assignment.
func (v responseValues) assign(stmt *ast.AssignStmt, direct bool) {
	var value responseValue
	if direct && len(stmt.Rhs) == 1 {
		value = v.source(stmt.Rhs[0])
	}
	for i, lhs := range stmt.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Obj != nil {
			delete(v, id.Obj)
			if i == 0 && value != (responseValue{}) {
				v[id.Obj] = value
			}
		}
	}
}
