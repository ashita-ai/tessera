package discovery

import (
	"go/ast"
	"go/token"
)

func httpHandlerSignature(fn *ast.FuncType, imports map[string]string) bool {
	params := fn.Params.List
	if len(params) != 2 || fn.Params.NumFields() != 2 || fn.Results.NumFields() != 0 ||
		!fromPackage(params[0].Type, imports, "net/http", "ResponseWriter") {
		return false
	}
	ptr, ok := params[1].Type.(*ast.StarExpr)
	return ok && fromPackage(ptr.X, imports, "net/http", "Request")
}

// Accept a single local HandlerFunc decorator returning a closure. Guards
// may deny a request. The last statement must pass both original arguments
// to the sole handler parameter. Siblings may lack parser object resolution.
func forwardsHTTP(fn *ast.FuncDecl, imports map[string]string) bool {
	if fn.Type.Params.NumFields() != 1 || fn.Type.Results.NumFields() != 1 || len(fn.Body.List) != 1 ||
		!fromPackage(fn.Type.Params.List[0].Type, imports, "net/http", "HandlerFunc") ||
		!fromPackage(fn.Type.Results.List[0].Type, imports, "net/http", "HandlerFunc") {
		return false
	}
	param := fn.Type.Params.List[0]
	lit, ok := goSpanReturn(fn.Body.List[0]).(*ast.FuncLit)
	if !ok || len(param.Names) != 1 || !httpHandlerSignature(lit.Type, imports) || len(lit.Body.List) == 0 {
		return false
	}
	args := lit.Type.Params.List
	if len(args[0].Names) != 1 || len(args[1].Names) != 1 {
		return false
	}
	next, w, r := param.Names[0].Name, args[0].Names[0].Name, args[1].Names[0].Name
	if next == "_" || w == "_" || r == "_" || next == w || next == r || w == r {
		return false
	}
	stmts := lit.Body.List
	last, ok := stmts[len(stmts)-1].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := last.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 2 || call.Ellipsis.IsValid() {
		return false
	}
	is := func(x ast.Expr, name string) bool {
		id, ok := x.(*ast.Ident)
		return ok && id.Name == name
	}
	if !is(call.Fun, next) || !is(call.Args[0], w) || !is(call.Args[1], r) {
		return false
	}
	for _, stmt := range stmts[:len(stmts)-1] {
		guard, ok := stmt.(*ast.IfStmt)
		if !ok || guard.Init != nil || guard.Else != nil || len(guard.Body.List) == 0 {
			return false
		}
		if _, ok := guard.Body.List[len(guard.Body.List)-1].(*ast.ReturnStmt); !ok {
			return false
		}
		// Keep the writer out of predicates and the request out of denial
		// responses. An alternate handler could otherwise take both.
		for _, part := range []ast.Node{guard.Cond, guard.Body} {
			for n := range ast.Preorder(part) {
				switch v := n.(type) {
				case *ast.FuncLit, *ast.AssignStmt, *ast.DeclStmt, *ast.IncDecStmt, *ast.GoStmt, *ast.DeferStmt:
					return false
				case *ast.UnaryExpr:
					if v.Op == token.AND {
						return false
					}
				case *ast.Ident:
					if v.Name == next || (part == guard.Cond && v.Name == w) || (part == guard.Body && v.Name == r) {
						return false
					}
				}
			}
		}
	}
	return true
}

// Do not resolve arbitrary factories or nested calls as named handlers.
func httpMiddlewareSymbols(call *ast.CallExpr, imports map[string]string, types map[*ast.Object]string) (string, string) {
	if len(call.Args) != 1 || call.Ellipsis.IsValid() {
		return "", ""
	}
	symbol := func(x ast.Expr) string {
		switch ast.Unparen(x).(type) {
		case *ast.Ident, *ast.SelectorExpr:
			return goHandlerSymbol(ast.Unparen(x), imports, types)
		}
		return ""
	}
	return symbol(call.Fun), symbol(call.Args[0])
}
