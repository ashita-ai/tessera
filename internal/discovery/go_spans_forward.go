package discovery

import (
	"go/ast"
	"go/token"
)

// Consider one layer of local middleware with a package function as the
// first argument. Additional settings must be literal strings, so there
// cannot be a choice of handlers at the registration site.
func goSpanWrapped(call *ast.CallExpr) string {
	if len(call.Args) == 0 || call.Ellipsis.IsValid() {
		return ""
	}
	id, ok := call.Args[0].(*ast.Ident)
	if !ok || !localFunction(id) {
		return ""
	}
	for _, arg := range call.Args[1:] {
		if lit, ok := arg.(*ast.BasicLit); !ok || lit.Kind != token.STRING {
			return ""
		}
	}
	return id.Name
}

// Use import paths for identity across files, including renamed imports.
// An unqualified type is local to the package under consideration.
func goSpanType(x ast.Expr, imports map[string]string) string {
	switch v := x.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		if pkg, ok := v.X.(*ast.Ident); ok && imports[pkg.Name] != "" {
			return imports[pkg.Name] + "." + v.Sel.Name
		}
	}
	return ""
}

// Only recognize func(*T) error, and compare the closure's request type
// to the concrete handler's before assigning the route.
func goSpanRequest(fn *ast.FuncType, imports map[string]string) string {
	if fn.Params.NumFields() != 1 || fn.Results.NumFields() != 1 || goSpanType(fn.Results.List[0].Type, imports) != "error" {
		return ""
	}
	if ptr, ok := fn.Params.List[0].Type.(*ast.StarExpr); ok {
		return goSpanType(ptr.X, imports)
	}
	return ""
}

func goSpanReturn(stmt ast.Stmt) ast.Expr {
	if ret, ok := stmt.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
		return ret.Results[0]
	}
	return nil
}

func goSpanForwarding(fn *ast.FuncDecl, imports map[string]string) string {
	params := fn.Type.Params.List
	if len(params) == 0 || len(params[0].Names) != 1 || fn.Type.Results.NumFields() != 1 || len(fn.Body.List) != 1 {
		return ""
	}
	handler := goSpanType(params[0].Type, imports)
	if handler == "" || handler != goSpanType(fn.Type.Results.List[0].Type, imports) {
		return ""
	}
	for _, p := range params[1:] {
		if goSpanType(p.Type, imports) != "string" {
			return ""
		}
	}
	lit, ok := goSpanReturn(fn.Body.List[0]).(*ast.FuncLit)
	if !ok || len(lit.Body.List) == 0 {
		return ""
	}
	request := goSpanRequest(lit.Type, imports)
	if request == "" || len(lit.Type.Params.List[0].Names) != 1 || len(lit.Type.Results.List[0].Names) != 0 {
		return ""
	}
	next, req := params[0].Names[0].Name, lit.Type.Params.List[0].Names[0].Name
	if next == req || next == "_" || req == "_" {
		return ""
	}
	last := lit.Body.List[len(lit.Body.List)-1]
	call, ok := goSpanReturn(last).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || call.Ellipsis.IsValid() {
		return ""
	}
	target, _ := call.Fun.(*ast.Ident)
	arg, _ := call.Args[0].(*ast.Ident)
	if target == nil || target.Name != next || arg == nil || arg.Name != req {
		return ""
	}
	if !goSpanUnchanged(lit.Body, last, next, req) {
		return ""
	}
	return request
}

// Siblings are parsed without object resolution. Reject any other use
// of next. Permit the request only as a selector receiver or an argument
// of a different arity, excluding rebinding, escape by address, aliases,
// and competing single-request calls even inside a guard.
func goSpanUnchanged(body *ast.BlockStmt, last ast.Stmt, next, req string) bool {
	valid := true
	ast.PreorderStack(body, nil, func(n ast.Node, stack []ast.Node) bool {
		if !valid || n == last {
			return false
		}
		if _, early := n.(*ast.ReturnStmt); early && len(stack) == 1 {
			valid = false // An unconditional return would bypass the handler.
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		switch id.Name {
		case next:
			valid = false
		case req:
			switch parent := stack[len(stack)-1].(type) {
			case *ast.SelectorExpr:
				valid = parent.X == id
			case *ast.CallExpr:
				valid = parent.Fun != id && len(parent.Args) > 1
			default:
				valid = false
			}
		}
		return false
	})
	return valid
}
