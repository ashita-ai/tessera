package discovery

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"strings"
)

// A concrete URL cannot identify a route template by itself. Keep an
// httptest.NewRequest as a candidate only when adjacent SetPathValue calls
// on the same local bind exact, unique segment values. Never retain values.
func goPathValueTests(data []byte, match func(string, int, string, string)) {
	if !bytes.Contains(data, []byte("SetPathValue")) || !bytes.Contains(data, []byte("net/http/httptest")) {
		return
	}
	set := token.NewFileSet()
	f, err := parser.ParseFile(set, "", data, 0)
	if err != nil {
		return
	}
	imports := map[string]string{}
	for _, imp := range f.Imports {
		pkg := goLiteral(imp.Path)
		name := path.Base(pkg)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = pkg
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Recv != nil || !goTestName.MatchString(fn.Name.Name) {
			continue
		}
		for i, stmt := range fn.Body.List {
			a, ok := stmt.(*ast.AssignStmt)
			if !ok || a.Tok != token.DEFINE || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
				continue
			}
			id, ok := a.Lhs[0].(*ast.Ident)
			if !ok || id.Obj == nil {
				continue
			}
			req, ok := a.Rhs[0].(*ast.CallExpr)
			if !ok || len(req.Args) != 3 || !fromPackage(req.Fun, imports, "net/http/httptest", "NewRequest") {
				continue
			}
			verb := goLiteral(req.Args[0])
			if field, ok := req.Args[0].(*ast.SelectorExpr); ok && strings.HasPrefix(field.Sel.Name, "Method") && fromPackage(field, imports, "net/http", field.Sel.Name) {
				verb = strings.ToUpper(strings.TrimPrefix(field.Sel.Name, "Method"))
			}
			if !isHTTPMethod(verb) {
				continue
			}
			template := goPathTemplate(goLiteral(req.Args[1]), id.Obj, fn.Body.List[i+1:])
			if template != "" {
				match(verb+" "+template, set.PositionFor(req.Pos(), false).Line, "path_value", "request_constructor")
			}
		}
	}
}

var goPathName = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]{0,127}$`)

func goPathTemplate(target string, req *ast.Object, rest []ast.Stmt) string {
	if len(target) > 1024 || !strings.HasPrefix(target, "/") || strings.ContainsAny(target, "?%#{}\\ \r\n\t") {
		return ""
	}
	parts := strings.Split(target, "/")
	names := map[string]bool{}
	for _, stmt := range rest {
		expr, ok := stmt.(*ast.ExprStmt)
		if !ok {
			break
		}
		call, ok := expr.X.(*ast.CallExpr)
		if !ok {
			break
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "SetPathValue" {
			break
		}
		receiver, ok := sel.X.(*ast.Ident)
		if !ok || receiver.Obj != req || len(call.Args) != 2 {
			return ""
		}
		name, value := goLiteral(call.Args[0]), goLiteral(call.Args[1])
		if names[name] || !goPathName.MatchString(name) || value == "" || len(names) >= 12 {
			return ""
		}
		idx := -1
		for i, part := range parts {
			if part == value {
				if idx != -1 {
					return ""
				}
				idx = i
			}
		}
		if idx < 0 || strings.ContainsAny(value, "{}") {
			return ""
		}
		parts[idx] = "{" + name + "}"
		names[name] = true
	}
	if len(names) == 0 {
		return ""
	}
	return strings.Join(parts, "/")
}
