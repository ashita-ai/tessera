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

// Keep parameter positions, not source expressions or runtime identifiers.
// Only inline simple file constants and unambiguous endpoint initializers.
func goRequestPath(x ast.Expr, values map[string]string, depth int) string {
	if depth > 15 {
		return "{}"
	}
	switch expr := x.(type) {
	case *ast.BasicLit:
		return goLiteral(expr)
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			return goRequestPath(expr.X, values, depth+1) + goRequestPath(expr.Y, values, depth+1)
		}
	case *ast.CallExpr:
		if len(expr.Args) > 0 {
			switch goCallName(expr) {
			case "Sprintf":
				return goFormatArg.ReplaceAllString(goLiteral(expr.Args[0]), "{}")
			case "Getenv", "envOr":
				if key := goLiteral(expr.Args[0]); key != "" {
					return "{" + key + "}"
				}
			}
		}
	case *ast.Ident:
		if v := values[expr.Name]; v != "" {
			return v
		}
	case *ast.SelectorExpr:
		if v := values["."+expr.Sel.Name]; v != "" {
			return v
		}
	}
	return "{}"
}

// Some routers wrap HandleFunc("POST "+path, ...) in a local registration
// helper. Only substitute a literal passed to that exact parameter.
func goRegistrations(file *ast.File) map[string]goRegistration {
	out := map[string]goRegistration{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil {
			continue
		}
		param := map[string]int{}
		for _, field := range fn.Type.Params.List {
			for _, id := range field.Names {
				param[id.Name] = len(param)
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
			method := strings.TrimSpace(goLiteral(expr.X))
			if i, ok := param[id.Name]; ok && isHTTPMethod(method) {
				out[fn.Name.Name] = goRegistration{i, method}
			}
			return true
		})
	}
	return out
}

func analyzeGoHTTP(sig *codeSignals, path, content string) string {
	if !strings.Contains(content, "json:") && !strings.Contains(content, "MarshalJSON") && !strings.Contains(content, "http") && !strings.Contains(content, "Handle") && !strings.Contains(content, "Getenv") && !reGoFramework.MatchString(content) {
		return content
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, content, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		return content
	}
	sig.responses.inspect(fset, file, path)
	var masked []byte
	for _, comment := range file.Comments {
		masked = maskComment(content, masked, fset.PositionFor(comment.Pos(), false).Offset, fset.PositionFor(comment.End(), false).Offset)
	}
	if masked != nil {
		content = string(masked)
	}
	values := map[string]string{}
	if strings.Contains(content, "NewRequest") || strings.Contains(content, "Method") {
		ast.Inspect(file, func(n ast.Node) bool {
			var name, value string
			switch node := n.(type) {
			case *ast.ValueSpec:
				if len(node.Names) == 1 && len(node.Values) == 1 {
					name, value = node.Names[0].Name, goRequestPath(node.Values[0], nil, 0)
				}
			case *ast.KeyValueExpr:
				if field, ok := node.Key.(*ast.Ident); ok {
					name, value = "."+field.Name, goRequestPath(node.Value, nil, 0)
				}
			}
			if name != "" {
				if v, seen := values[name]; seen && v != value {
					value = ""
				}
				values[name] = value
			}
			return true
		})
	}
	var helpers map[string]goRegistration
	if strings.Contains(content, "Handle") {
		helpers = goRegistrations(file)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) == 0 {
			return true
		}
		line := fset.PositionFor(c.Pos(), false).Line
		name := goCallName(c)
		if helper, ok := helpers[name]; ok && helper.index < len(c.Args) {
			sig.addRoute(helper.method, goLiteral(c.Args[helper.index]), path, line)
			return true
		}
		if name == "HandleFunc" || name == "Handle" {
			pattern := goLiteral(c.Args[0])
			method, route, found := strings.Cut(pattern, " ")
			if !found {
				method, route = "GET", pattern
			}
			if isHTTPMethod(method) {
				sig.addRoute(method, route, path, line)
				if len(c.Args) == 2 {
					sig.responses.register(path, line, c.Args[1])
				}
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
			raw := goLiteral(c.Args[0])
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
					if i > 0 && strings.HasPrefix(goLiteral(c.Args[i-1]), "/") {
						address = c.Args[i-1]
					}
					break
				}
			}
		}
		if method != "" && address != nil {
			raw, env := splitOrigin(goRequestPath(address, values, 0))
			sig.addCall(method, raw, env, fmt.Sprintf("%s:%d", path, line))
		}
		return true
	})
	return content
}
