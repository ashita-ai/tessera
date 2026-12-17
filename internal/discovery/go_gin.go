package discovery

import (
	"go/ast"
	"go/token"
	"path"
	"strconv"
	"strings"
)

const ginPackage = "github.com/gin-gonic/gin"

// An empty base with ok=true means a Gin group with an unknown mount.
// Its relative routes must never fall through as registrations at root.
func (v goHTTPValues) ginBase(expr ast.Expr, depth int) (base string, ok bool) {
	if depth > 16 {
		return "", true
	}
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if x.Obj == nil {
			return "", false
		}
		switch decl := x.Obj.Decl.(type) {
		case *ast.Field:
			if ptr, pointer := decl.Type.(*ast.StarExpr); pointer {
				if fromPackage(ptr.X, v.imports, ginPackage, "RouterGroup") {
					return "", true
				}
				if fromPackage(ptr.X, v.imports, ginPackage, "Engine") {
					base, ok = "/", true
				}
			}
		case *ast.AssignStmt:
			if len(decl.Lhs) == 1 && len(decl.Rhs) == 1 && decl.Tok == token.DEFINE {
				base, ok = v.ginBase(decl.Rhs[0], depth+1)
			}
		case *ast.ValueSpec:
			if len(decl.Values) == 1 && len(decl.Names) == 1 {
				base, ok = v.ginBase(decl.Values[0], depth+1)
			}
		}
		if v.mutated[x.Obj] {
			base = ""
		}
	case *ast.CallExpr:
		if fromPackage(x.Fun, v.imports, ginPackage, "New") || fromPackage(x.Fun, v.imports, ginPackage, "Default") {
			return "/", true
		}
		if sel, yes := x.Fun.(*ast.SelectorExpr); yes && sel.Sel.Name == "Group" && len(x.Args) > 0 {
			base, ok = v.ginBase(sel.X, depth+1)
			if ok {
				base = v.ginPath(base, x.Args[0])
			}
		}
	}
	return base, ok
}

func (v goHTTPValues) ginPath(base string, expr ast.Expr) string {
	if base == "" {
		return ""
	}
	part, ok := v.path(expr, true, 0)
	if !ok || len(base)+len(part) > 4096 || strings.Contains(part, "{}") {
		return ""
	}
	// Route keys use the same trailing slash convention as addRoute.
	return path.Join(base, part)
}

func ginContext(fn *ast.FuncDecl, imports map[string]string) *ast.Object {
	if fn.Body == nil || fn.Type.Params.NumFields() != 1 || fn.Type.Results.NumFields() != 0 {
		return nil
	}
	param := fn.Type.Params.List[0]
	ptr, ok := param.Type.(*ast.StarExpr)
	if !ok || len(param.Names) != 1 || !fromPackage(ptr.X, imports, ginPackage, "Context") {
		return nil
	}
	return param.Names[0].Obj
}

// Only a direct HTTP 200 JSON write establishes a response. Ignore a
// separate error branch only when it sends an error status and returns.
func inspectGinResponse(fs *token.FileSet, fn *ast.FuncDecl, imports map[string]string) *responseFunc {
	ctx := ginContext(fn, imports)
	if ctx == nil {
		return nil
	}
	out := &responseFunc{gin: true}
	if fn.Recv != nil {
		if len(fn.Recv.List) != 1 {
			return nil
		}
		out.receiver = localTypeName(fn.Recv.List[0].Type)
		if out.receiver == "" {
			return nil
		}
	}
	direct := map[ast.Stmt]bool{}
	var writer *ast.CallExpr
	allowed := map[*ast.Ident]bool{}
	for _, stmt := range fn.Body.List {
		direct[stmt] = true
		call, receiver := ginJSONCall(stmt, ctx)
		if call != nil && responseOK(call.Args[0], imports) {
			if writer != nil {
				return nil
			}
			writer = call
			allowed[receiver] = true
		}
	}
	if writer == nil {
		return nil
	}
	// Only accept other uses of the context that do not write a response.
	uses := map[*ast.Object]int{}
	valid := true
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BlockStmt:
			for i, stmt := range x.List {
				if i+1 >= len(x.List) {
					break
				}
				if _, ok := x.List[i+1].(*ast.ReturnStmt); !ok {
					continue
				}
				if c, receiver := ginJSONCall(stmt, ctx); c != nil && ginErrorStatus(c.Args[0], imports) {
					allowed[receiver] = true
				}
			}
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && id.Obj == ctx {
				switch x.Sel.Name {
				case "Request", "Param", "Query", "DefaultQuery", "GetQuery", "GetHeader", "Get", "MustGet", "GetString", "ShouldBindJSON", "ShouldBindQuery":
					allowed[id] = true
				}
			}
		case *ast.Ident:
			if x.Obj != nil {
				uses[x.Obj]++
			}
			if x.Obj == ctx && !allowed[x] {
				valid = false
			}
		}
		return valid
	})
	if !valid {
		return nil
	}
	out.location = goResponseLocation(fs, writer)
	value := responseInitializer(writer.Args[1], direct, uses)
	if lit, ok := value.(*ast.CompositeLit); ok && fromPackage(lit.Type, imports, ginPackage, "H") {
		out.literal = literalMapKeys(fs, lit, true)
	} else if m := literalResponseMap(fs, value); m != nil {
		out.literal = m
	} else {
		out.typed = typedPayload(fs, fn, imports, value)
	}
	return out
}

func ginJSONCall(stmt ast.Stmt, ctx *ast.Object) (*ast.CallExpr, *ast.Ident) {
	s, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return nil, nil
	}
	c, ok := s.X.(*ast.CallExpr)
	if !ok || len(c.Args) != 2 {
		return nil, nil
	}
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "JSON" {
		return nil, nil
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Obj != ctx {
		return nil, nil
	}
	return c, id
}

func ginErrorStatus(expr ast.Expr, imports map[string]string) bool {
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.INT {
		n, err := strconv.Atoi(lit.Value)
		return err == nil && n >= 400 && n < 600
	}
	for _, status := range []string{"StatusBadRequest", "StatusUnauthorized", "StatusForbidden", "StatusNotFound", "StatusConflict", "StatusUnprocessableEntity", "StatusInternalServerError", "StatusServiceUnavailable"} {
		if fromPackage(expr, imports, "net/http", status) {
			return true
		}
	}
	return false
}
