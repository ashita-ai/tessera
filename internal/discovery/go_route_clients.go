package discovery

import (
	"go/ast"
	"go/token"
	"net/url"
	"path"
	"strings"
)

// Field initializers and request helpers are scoped to an explicit local type.
// A single shallow copy of a receiver retains that type too.
func (v goHTTPValues) fieldName(sel *ast.SelectorExpr) string {
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Obj == nil || v.mutated[id.Obj] {
		return ""
	}
	typ, _ := localReceiver(id.Obj)
	if typ == "" {
		if d, ok := id.Obj.Decl.(*ast.AssignStmt); ok && len(d.Lhs) == 1 && len(d.Rhs) == 1 {
			if star, ok := d.Rhs[0].(*ast.StarExpr); ok {
				if src, ok := star.X.(*ast.Ident); ok && src.Obj != nil && !v.mutated[src.Obj] {
					typ, _ = localReceiver(src.Obj)
				}
			}
		}
	}
	if typ == "" {
		return ""
	}
	return typ + "." + sel.Sel.Name
}

func (v goHTTPValues) fromPackage(sel *ast.SelectorExpr, pkg string) bool {
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Obj == nil && v.imports[id.Name] == pkg
}

// Only interpret String and JoinPath on a URL traceable to net/url.Parse.
// Preserve a concrete or environment-based origin, including its base path.
func (v goHTTPValues) urlValue(x ast.Expr, depth int) (string, bool) {
	if depth > 12 {
		return "", false
	}
	switch expr := x.(type) {
	case *ast.StarExpr:
		return v.urlValue(expr.X, depth+1)
	case *ast.SelectorExpr:
		if init := v.fields[v.fieldName(expr)]; init != nil {
			return v.urlValue(init, depth+1)
		}
	case *ast.Ident:
		if expr.Obj == nil || v.mutated[expr.Obj] {
			break
		}
		d, ok := expr.Obj.Decl.(*ast.AssignStmt)
		if !ok || len(d.Rhs) != 1 || d.Tok != token.DEFINE {
			break
		}
		if first, ok := d.Lhs[0].(*ast.Ident); ok && first.Obj == expr.Obj {
			base, valid := v.urlValue(d.Rhs[0], depth+1)
			if route := v.urlPaths[expr.Obj]; valid && route != nil && route.End() < expr.Pos() {
				return goReplaceURLPath(base, v.constant(route))
			}
			return base, valid
		}
	case *ast.CallExpr:
		sel, ok := expr.Fun.(*ast.SelectorExpr)
		if !ok || len(expr.Args) != 1 {
			break
		}
		switch sel.Sel.Name {
		case "Parse":
			if v.fromPackage(sel, "net/url") {
				return v.path(expr.Args[0], false, depth+1), true
			}
		case "JoinPath":
			if base, ok := v.urlValue(sel.X, depth+1); ok {
				return goJoinURL(base, v.constant(expr.Args[0]))
			}
		case "ResolveReference":
			if base, ok := v.urlValue(sel.X, depth+1); ok {
				return goReplaceURLPath(base, v.referencePath(expr.Args[0]))
			}
		}
	}
	return "", false
}

// ResolveReference(&url.URL{Path: route}) replaces only the path. Any
// additional field could also change the destination.
func (v goHTTPValues) referencePath(x ast.Expr) string {
	addr, ok := x.(*ast.UnaryExpr)
	if !ok || addr.Op != token.AND {
		return ""
	}
	lit, ok := addr.X.(*ast.CompositeLit)
	if !ok || len(lit.Elts) != 1 {
		return ""
	}
	typ, ok := lit.Type.(*ast.SelectorExpr)
	if !ok || typ.Sel.Name != "URL" || !v.fromPackage(typ, "net/url") {
		return ""
	}
	if pair, ok := lit.Elts[0].(*ast.KeyValueExpr); ok {
		if key, ok := pair.Key.(*ast.Ident); ok && key.Name == "Path" {
			return v.constant(pair.Value)
		}
	}
	return ""
}

func goReplaceURLPath(base, route string) (string, bool) {
	if strings.HasPrefix(base, "{") {
		if key, _, ok := strings.Cut(base, "}"); ok {
			return goJoinURL(key+"}", route)
		}
	}
	if u, err := url.Parse(base); err == nil && u.Host != "" && u.User == nil && (u.Scheme == "https" || u.Scheme == "http") {
		return goJoinURL(u.Scheme+"://"+u.Host, route)
	}
	return "", false
}

func goJoinURL(base, route string) (string, bool) {
	if !strings.HasPrefix(route, "/") || path.Clean(route) != route ||
		strings.ContainsAny(route, "?#%") || strings.ContainsAny(base, "?#") || len(base)+len(route) > 4096 {
		return "", false
	}
	return strings.TrimSuffix(base, "/") + route, true
}

type goRequestHelper struct {
	index        int
	method, base string
}

// A same-file method may send a request with a fixed verb and a path
// supplied by its caller. Only follow one hop, with one request constructor
// and an unchanged string parameter passed directly to URL.JoinPath.
func (v goHTTPValues) requestHelpers(file *ast.File) map[string]goRequestHelper {
	out := map[string]goRequestHelper{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Body == nil {
			continue
		}
		typ := localTypeName(fn.Recv.List[0].Type)
		if typ == "" {
			continue
		}
		key := typ + "." + fn.Name.Name
		_, duplicate := out[key]
		out[key] = goRequestHelper{}
		if duplicate {
			continue
		}
		var request *ast.CallExpr
		count := 0
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if _, nested := n.(*ast.FuncLit); nested {
				return false
			}
			if c, ok := n.(*ast.CallExpr); ok {
				if name := goCallName(c); name == "NewRequest" || name == "NewRequestWithContext" {
					request, count = c, count+1
				}
			}
			return true
		})
		if count == 1 {
			out[key] = v.requestHelper(fn, request)
		}
	}
	return out
}

func (v goHTTPValues) requestHelper(fn *ast.FuncDecl, c *ast.CallExpr) goRequestHelper {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || !v.fromPackage(sel, "net/http") {
		return goRequestHelper{}
	}
	index := 0
	if sel.Sel.Name == "NewRequestWithContext" {
		index = 1
	}
	if len(c.Args) != index+3 {
		return goRequestHelper{}
	}
	method := v.method(c.Args[index])
	str, ok := c.Args[index+1].(*ast.CallExpr)
	if method == "" || !ok || goCallName(str) != "String" || len(str.Args) != 0 {
		return goRequestHelper{}
	}
	stringSel, ok := str.Fun.(*ast.SelectorExpr)
	if !ok {
		return goRequestHelper{}
	}
	join, ok := stringSel.X.(*ast.CallExpr)
	if !ok || len(join.Args) != 1 {
		return goRequestHelper{}
	}
	joinSel, ok := join.Fun.(*ast.SelectorExpr)
	if !ok || joinSel.Sel.Name != "JoinPath" {
		return goRequestHelper{}
	}
	base, ok := v.urlValue(joinSel.X, 0)
	arg, isID := join.Args[0].(*ast.Ident)
	if !ok || !isID || arg.Obj == nil || v.mutated[arg.Obj] {
		return goRequestHelper{}
	}
	i := 0
	for _, param := range fn.Type.Params.List {
		for _, id := range param.Names {
			if id.Obj == arg.Obj {
				if typ, ok := param.Type.(*ast.Ident); ok && typ.Name == "string" {
					return goRequestHelper{i, method, base}
				}
				return goRequestHelper{}
			}
			i++
		}
	}
	return goRequestHelper{}
}
