package localreview

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"slices"
	"strconv"
)

// HTTPResultTrace connects a function's first result to an HTTP response.
// A route may serve other responses. A trace does not establish a field read.
type HTTPResultTrace struct {
	Result string `json:"result"`
	Call   string `json:"call"`
	Encode string `json:"encode"`
}

// Only consider a direct HTTP handler or its single returned closure.
// A nested callback with its own response writer may handle another route.
func responseHandlerBody(fn *ast.FuncDecl) (*ast.FuncType, *ast.BlockStmt) {
	if fn.Body == nil {
		return nil, nil
	}
	if fn.Type.Results.NumFields() == 0 {
		return fn.Type, fn.Body
	}
	if len(fn.Body.List) == 1 {
		if ret, ok := fn.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			if lit, ok := ret.Results[0].(*ast.FuncLit); ok {
				return lit.Type, lit.Body
			}
		}
	}
	return nil, nil
}

func responsePackage(x ast.Expr, aliases map[string]string, pkg, name string) bool {
	sel, ok := x.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Obj == nil && aliases[id.Name] == pkg
}

// Keep this narrower than ordinary Go references. In particular a call for
// authorization, logging or pagination must not export its result type.
func scanResponseResults(set *token.FileSet, file *ast.File, dirs map[string]string, handlers []goHandlerOp, add func(wireSymKey, reviewOperation)) {
	if len(handlers) == 0 {
		return
	}
	aliases := map[string]string{}
	for _, imp := range file.Imports {
		pkg, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		alias := path.Base(pkg)
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		aliases[alias] = pkg
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		typ, body := responseHandlerBody(fn)
		if body == nil || typ.Params.NumFields() != 2 || len(typ.Params.List[0].Names) != 1 || !responsePackage(typ.Params.List[0].Type, aliases, "net/http", "ResponseWriter") {
			continue
		}
		writer := typ.Params.List[0].Names[0].Obj
		if writer == nil {
			continue
		}

		for _, h := range handlers {
			if set.PositionFor(fn.Pos(), false).Line != h.start || set.PositionFor(fn.End(), false).Line != h.end {
				continue
			}
			for _, stmt := range body.List {
				encode, value := responseEncoding(stmt, writer, aliases)
				if value == nil {
					continue
				}
				ref, call := responseCall(body, value, dirs)
				if call == nil || reassignedBefore(body, encode.Pos(), value, writer) {
					continue
				}
				ref.response = &HTTPResultTrace{Call: responseLine(set, call), Encode: responseLine(set, encode)}
				add(ref, h.op)
			}
		}
	}
}

func responseLine(set *token.FileSet, n ast.Node) string {
	pos := set.PositionFor(n.Pos(), false)
	return fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
}

func responseEncoding(stmt ast.Stmt, writer *ast.Object, aliases map[string]string) (*ast.CallExpr, *ast.Object) {
	var expr ast.Expr
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		expr = s.X
	case *ast.AssignStmt:
		if len(s.Rhs) != 1 {
			return nil, nil
		}
		expr = s.Rhs[0]
	}
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil, nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Encode" {
		return nil, nil
	}
	enc, ok := sel.X.(*ast.CallExpr)
	if !ok || len(enc.Args) != 1 || !responsePackage(enc.Fun, aliases, "encoding/json", "NewEncoder") {
		return nil, nil
	}
	w, ok := enc.Args[0].(*ast.Ident)
	if !ok || w.Obj != writer {
		return nil, nil
	}
	value, ok := call.Args[0].(*ast.Ident)
	if !ok {
		return nil, nil
	}
	return call, value.Obj
}

// Only the first result of a fresh binding in this block can participate.
// Require a resolved package import. A method with the same name is unrelated.
func responseCall(body *ast.BlockStmt, value *ast.Object, dirs map[string]string) (wireSymKey, *ast.CallExpr) {
	s, ok := value.Decl.(*ast.AssignStmt)
	if !ok || s.Tok != token.DEFINE || len(s.Rhs) != 1 || len(s.Lhs) == 0 || !slices.Contains(body.List, ast.Stmt(s)) {
		return wireSymKey{}, nil
	}
	id, ok := s.Lhs[0].(*ast.Ident)
	if !ok || id.Obj != value {
		return wireSymKey{}, nil
	}
	call, ok := s.Rhs[0].(*ast.CallExpr)
	if !ok {
		return wireSymKey{}, nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !sel.Sel.IsExported() {
		return wireSymKey{}, nil
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Obj != nil || dirs[pkg.Name] == "" {
		return wireSymKey{}, nil
	}
	return wireSymKey{dir: dirs[pkg.Name], name: sel.Sel.Name}, call
}

func reassignedBefore(body *ast.BlockStmt, before token.Pos, objects ...*ast.Object) bool {
	changed := false
	mark := func(e ast.Expr, decl ast.Node) {
		if e == nil {
			return
		}
		if id, ok := ast.Unparen(e).(*ast.Ident); ok && id.Obj != nil && id.Obj.Decl != decl && slices.Contains(objects, id.Obj) {
			changed = true
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil || changed || n.Pos() >= before {
			return false
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				mark(lhs, x)
			}
		case *ast.RangeStmt:
			mark(x.Key, x)
			mark(x.Value, x)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				mark(x.X, nil)
			}
		}
		return true
	})
	return changed
}

func firstWireResult(fn *ast.FuncDecl) string {
	if fn.Type.TypeParams.NumFields() != 0 || fn.Type.Results.NumFields() == 0 {
		return ""
	}
	x := ast.Unparen(fn.Type.Results.List[0].Type)
	if arr, ok := x.(*ast.ArrayType); ok && arr.Len == nil {
		x = ast.Unparen(arr.Elt)
	}
	if ptr, ok := x.(*ast.StarExpr); ok {
		x = ast.Unparen(ptr.X)
	}
	if id, ok := x.(*ast.Ident); ok && id.IsExported() {
		return id.Name
	}
	return ""
}

func earlierResponse(a, b *HTTPResultTrace) bool {
	if b == nil {
		return true
	}
	if a.Call != b.Call {
		return a.Call < b.Call
	}
	return a.Encode < b.Encode
}

func saveResponse(dst map[string]map[reviewOperation]*HTTPResultTrace, name string, op reviewOperation, trace *HTTPResultTrace) {
	if dst[name] == nil {
		dst[name] = map[reviewOperation]*HTTPResultTrace{}
	}
	if earlierResponse(trace, dst[name][op]) {
		dst[name][op] = trace
	}
}
