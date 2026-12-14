package discovery

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
)

type goRegistration struct {
	index  int
	method string
}

func goLiteral(x ast.Expr) string {
	if literal, ok := x.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		value, _ := strconv.Unquote(literal.Value)
		return value
	}
	return ""
}

func goCallName(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.Ident:
		return f.Name
	}
	return ""
}

func goMethod(x ast.Expr) string {
	if selector, ok := x.(*ast.SelectorExpr); ok && strings.HasPrefix(selector.Sel.Name, "Method") {
		method := strings.ToUpper(strings.TrimPrefix(selector.Sel.Name, "Method"))
		if isHTTPMethod(method) {
			return method
		}
	}
	if method := goLiteral(x); isHTTPMethod(method) {
		return method
	}
	return ""
}

var goFormatArg = regexp.MustCompile(`%[-+0-9.#]*[sdvqxf]`)

// Use the parser's file-local declaration identities for shadowing. This
// requires neither package loading nor following imports from the checkout.
type goHTTPValues struct {
	fields  map[string]string
	mutated map[*ast.Object]bool
	loops   map[*ast.BinaryExpr][]string
}

func collectGoValues(file *ast.File) goHTTPValues {
	v := goHTTPValues{
		fields:  map[string]string{},
		mutated: map[*ast.Object]bool{},
		loops:   map[*ast.BinaryExpr][]string{},
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Obj != nil && id.Obj.Decl != node {
					v.mutated[id.Obj] = true
				}
			}
		case *ast.KeyValueExpr:
			if field, ok := node.Key.(*ast.Ident); ok {
				value := (goHTTPValues{}).path(node.Value, false, 0)
				if old, exists := v.fields[field.Name]; exists && old != value {
					value = ""
				}
				v.fields[field.Name] = value
			}
		case *ast.RangeStmt:
			id, ok := node.Value.(*ast.Ident)
			if !ok || id.Obj == nil || node.Tok != token.DEFINE {
				return true
			}
			list, ok := node.X.(*ast.CompositeLit)
			if !ok || len(list.Elts) > 8 {
				return true
			}
			array, ok := list.Type.(*ast.ArrayType)
			if !ok {
				return true
			}
			if typ, ok := array.Elt.(*ast.Ident); !ok || typ.Name != "string" {
				return true
			}
			var methods []string
			for _, item := range list.Elts {
				method := goMethod(item)
				if method == "" {
					return true
				}
				methods = append(methods, method)
			}
			// Only direct statements in the loop body apply to every
			// method. A nested condition may restrict the set further.
			for _, stmt := range node.Body.List {
				direct, ok := stmt.(*ast.ExprStmt)
				if !ok {
					continue
				}
				call, ok := direct.X.(*ast.CallExpr)
				if !ok || len(call.Args) < 2 {
					continue
				}
				if expr, ok := call.Args[0].(*ast.BinaryExpr); ok && expr.Op == token.ADD {
					if verb, ok := expr.X.(*ast.Ident); ok && verb.Obj == id.Obj {
						v.loops[expr] = methods
					}
				}
			}
		}
		return true
	})
	return v
}

// Registrations require a fully static path. For requests, preserve dynamic
// parameter positions. Bound both recursion and expansion of repeated aliases.
func (v goHTTPValues) path(x ast.Expr, static bool, depth int) string {
	if depth > 12 {
		return "{}"
	}
	switch expr := x.(type) {
	case *ast.BasicLit:
		return goLiteral(expr)
	case *ast.ParenExpr:
		return v.path(expr.X, static, depth+1)
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			left, right := v.path(expr.X, static, depth+1), v.path(expr.Y, static, depth+1)
			if len(left)+len(right) <= 4096 {
				return left + right
			}
		}
	case *ast.Ident:
		if expr.Obj == nil || v.mutated[expr.Obj] || static && expr.Obj.Kind != ast.Con {
			break
		}
		switch d := expr.Obj.Decl.(type) {
		case *ast.ValueSpec:
			if len(d.Names) == 1 && len(d.Values) == 1 {
				return v.path(d.Values[0], static, depth+1)
			}
		case *ast.AssignStmt:
			if len(d.Lhs) == 1 && len(d.Rhs) == 1 && d.Tok == token.DEFINE {
				return v.path(d.Rhs[0], static, depth+1)
			}
		}
	case *ast.CallExpr:
		if !static && len(expr.Args) > 0 {
			switch goCallName(expr) {
			case "Sprintf":
				return goFormatArg.ReplaceAllString(goLiteral(expr.Args[0]), "{}")
			case "Getenv", "envOr":
				if key := goLiteral(expr.Args[0]); key != "" {
					return "{" + key + "}"
				}
			}
		}
	case *ast.SelectorExpr:
		if method := goMethod(expr); method != "" {
			return method
		}
		if !static && v.fields[expr.Sel.Name] != "" {
			return v.fields[expr.Sel.Name]
		}
	}
	return "{}"
}

func (v goHTTPValues) constant(expr ast.Expr) string {
	value := v.path(expr, true, 0)
	if strings.Contains(value, "{}") {
		return ""
	}
	return value
}

// ServeMux registers a catch-all with "/", while "/{$}" matches only
// the root. Framework methods such as router.GET use literal routes.
func muxRoute(path string) string {
	switch path {
	case "/":
		return ""
	case "/{$}":
		return "/"
	default:
		return path
	}
}

func (v goHTTPValues) pattern(expr ast.Expr) ([]string, string) {
	// for _, verb := range []string{http.MethodGet, http.MethodPost} {
	//     mux.HandleFunc(verb + " /path", handler)
	// }
	if add, ok := expr.(*ast.BinaryExpr); ok && len(v.loops[add]) > 0 {
		if id, ok := add.X.(*ast.Ident); ok && !v.mutated[id.Obj] {
			if path, ok := strings.CutPrefix(v.constant(add.Y), " "); ok {
				return v.loops[add], path
			}
		}
	}
	method, path, ok := strings.Cut(v.constant(expr), " ")
	if !ok || !isHTTPMethod(method) {
		return nil, ""
	}
	return []string{method}, path
}

// Some routers wrap HandleFunc("POST "+path, ...) in a local registration
// helper. Only substitute a literal passed to that exact parameter.
func (v goHTTPValues) registrations(file *ast.File) map[*ast.Object]goRegistration {
	out := map[*ast.Object]goRegistration{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil {
			continue
		}
		param := map[*ast.Object]int{}
		for _, field := range fn.Type.Params.List {
			for _, id := range field.Names {
				param[id.Obj] = len(param)
			}
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) < 2 || (goCallName(c) != "HandleFunc" && goCallName(c) != "Handle") {
				return true
			}
			expr, ok := c.Args[0].(*ast.BinaryExpr)
			if !ok || expr.Op != token.ADD {
				return true
			}
			id, ok := expr.Y.(*ast.Ident)
			if !ok {
				return true
			}
			method, space := strings.CutSuffix(goLiteral(expr.X), " ")
			if i, ok := param[id.Obj]; space && ok && !v.mutated[id.Obj] && isHTTPMethod(method) {
				out[fn.Name.Obj] = goRegistration{i, method}
			}
			return true
		})
	}
	return out
}

func analyzeGoHTTP(sig *codeSignals, path, content string) string {
	httpSource := strings.Contains(content, "http") || strings.Contains(content, "Handle") || strings.Contains(content, "Getenv") || reGoFramework.MatchString(content)
	inspect := httpSource || hasGoResponseSignals(content)
	fset := token.NewFileSet()
	mode := parser.ParseComments
	if !httpSource {
		mode |= parser.SkipObjectResolution
	}
	// Files without route, response or endpoint signals only need their
	// import block. A quoted driver name in a switch is not an import.
	if !inspect && !strings.Contains(content, "://") && !strings.Contains(content, "os.LookupEnv") &&
		!strings.Contains(content, "envOr(") && !reGoGRPCReg.MatchString(content) {
		if !strings.Contains(content, "import") {
			return content
		}
		mode = parser.ImportsOnly | parser.SkipObjectResolution
	}
	file, err := parser.ParseFile(fset, path, content, mode)
	if file == nil {
		return content
	}
	// A partially edited function can still have a complete import list.
	for _, spec := range file.Imports {
		if spec.Path != nil {
			matchPackageToInfra(sig, goLiteral(spec.Path))
		}
	}
	var masked []byte
	for _, comment := range file.Comments {
		masked = maskComment(content, masked, fset.PositionFor(comment.Pos(), false).Offset, fset.PositionFor(comment.End(), false).Offset)
	}
	if masked != nil {
		content = string(masked)
	}
	if err != nil || !inspect {
		return content
	}
	imports := sig.responses.inspect(fset, file, path)
	if !httpSource {
		return content
	}
	values := collectGoValues(file)
	var helpers map[*ast.Object]goRegistration
	if strings.Contains(content, "Handle") {
		helpers = values.registrations(file)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) == 0 {
			return true
		}
		line := fset.PositionFor(c.Pos(), false).Line
		name := goCallName(c)
		if id, ok := c.Fun.(*ast.Ident); ok {
			if helper, ok := helpers[id.Obj]; ok && helper.index < len(c.Args) {
				sig.addRoute(helper.method, muxRoute(values.constant(c.Args[helper.index])), path, line)
				return true
			}
		}
		if name == "HandleFunc" || name == "Handle" {
			methods, route := values.pattern(c.Args[0])
			for _, method := range methods {
				sig.addRoute(method, muxRoute(route), path, line)
			}
			if len(methods) == 1 && len(c.Args) == 2 {
				sig.responses.register(path, line, c.Args[1], imports)
			}
			return true
		}
		var method string
		var address ast.Expr
		switch {
		case name == "NewRequestWithContext" && len(c.Args) >= 3:
			method, address = goMethod(c.Args[1]), c.Args[2]
		case name == "NewRequest" && len(c.Args) >= 2:
			method, address = goMethod(c.Args[0]), c.Args[1]
		case isHTTPMethod(strings.ToUpper(name)):
			method = strings.ToUpper(name)
			raw := values.constant(c.Args[0])
			if strings.HasPrefix(raw, "/") && len(c.Args) >= 2 {
				sig.addRoute(method, raw, path, line)
				return true
			}
			address = c.Args[0]
		default:
			// Client helpers often take (ctx, http.MethodGet, path, ...).
			for i, arg := range c.Args {
				if _, ok := arg.(*ast.SelectorExpr); !ok {
					continue
				}
				if verb := goMethod(arg); verb != "" {
					method = verb
					if i+1 < len(c.Args) {
						address = c.Args[i+1]
					}
					if i > 0 && strings.HasPrefix(values.constant(c.Args[i-1]), "/") {
						address = c.Args[i-1]
					}
					break
				}
			}
		}
		if method != "" && address != nil {
			raw, env := splitOrigin(values.path(address, false, 0))
			sig.addCall(method, raw, env, fmt.Sprintf("%s:%d", path, line))
		}
		return true
	})
	return content
}
