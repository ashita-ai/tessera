package discovery

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Tokenize Go source using go/scanner so raw strings, rune literals and
// comments follow Go lexical rules instead of JavaScript rules.
func goTokens(src string) []jsToken {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, []byte(src), nil, 0)
	tokens := make([]jsToken, 0, min(len(src)/6, 16384))
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		line := file.Line(pos)
		switch tok {
		case token.ILLEGAL:
			continue
		case token.STRING:
			val, err := strconv.Unquote(lit)
			if err != nil {
				continue
			}
			tokens = append(tokens, jsToken{value: val, line: line, literal: true})
		case token.CHAR:
			tokens = append(tokens, jsToken{line: line, skipped: true})
		case token.SEMICOLON:
			if lit == ";" {
				tokens = append(tokens, jsToken{value: ";", line: line})
			}
		default:
			val := lit
			if val == "" {
				val = tok.String()
			}
			tokens = append(tokens, jsToken{value: val, line: line})
		}
	}
	return tokens
}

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

func (v goHTTPValues) method(x ast.Expr) string {
	if selector, ok := x.(*ast.SelectorExpr); ok && strings.HasPrefix(selector.Sel.Name, "Method") {
		// Accept incomplete snippets that omit their imports, but never a
		// shadowed identifier or a documented import of a different package.
		id, ok := selector.X.(*ast.Ident)
		if !ok || id.Obj != nil || !(v.imports[id.Name] == "net/http" || id.Name == "http" && len(v.aliases) == 0) {
			return ""
		}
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
	index    *goRouteIndex
	file     string
	imports  map[string]string
	aliases  map[string]bool
	fields   map[string]ast.Expr
	urlPaths map[*ast.Object]ast.Expr
	mutated  map[*ast.Object]bool
	loops    map[*ast.BinaryExpr][]string
}

func collectGoValues(file *ast.File, index *goRouteIndex, filename string, imports map[string]string) goHTTPValues {
	v := goHTTPValues{
		index: index, file: filename, imports: imports, aliases: map[string]bool{},
		fields:   map[string]ast.Expr{},
		urlPaths: map[*ast.Object]ast.Expr{},
		mutated:  map[*ast.Object]bool{},
		loops:    map[*ast.BinaryExpr][]string{},
	}
	for _, spec := range file.Imports {
		name := path.Base(goLiteral(spec.Path))
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if _, seen := v.aliases[name]; seen {
			delete(imports, name)
		}
		v.aliases[name] = spec.Name != nil
	}
	direct := map[*ast.AssignStmt]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.FuncDecl:
			if node.Body != nil {
				for _, stmt := range node.Body.List {
					if assignment, ok := stmt.(*ast.AssignStmt); ok {
						direct[assignment] = true
					}
				}
			}
		case *ast.AssignStmt:
			v.recordWrite(node, direct[node])
		case *ast.CompositeLit:
			typ := localTypeName(node.Type)
			if typ == "" {
				return true
			}
			for _, entry := range node.Elts {
				kv, ok := entry.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if field, ok := kv.Key.(*ast.Ident); ok {
					key := typ + "." + field.Name
					if _, seen := v.fields[key]; seen {
						v.fields[key] = nil
					} else {
						v.fields[key] = kv.Value
					}
				}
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
				method := v.method(item)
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

// A single unconditional Path write after parsing a URL can establish the
// endpoint. Other destination rewrites invalidate it, while queries are safe.
func (v goHTTPValues) recordWrite(node *ast.AssignStmt, direct bool) {
	for _, lhs := range node.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Obj != nil && id.Obj.Decl != node {
			v.mutated[id.Obj] = true
		}
		sel, ok := lhs.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		v.fields[v.fieldName(sel)] = nil
		switch sel.Sel.Name {
		case "Path", "RawPath", "Host", "Scheme", "Opaque", "User":
			if field, ok := sel.X.(*ast.SelectorExpr); ok {
				v.fields[v.fieldName(field)] = nil
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Obj == nil {
				continue
			}
			if sel.Sel.Name == "Path" && direct && node.Tok == token.ASSIGN &&
				len(node.Lhs) == 1 && len(node.Rhs) == 1 && v.urlPaths[id.Obj] == nil {
				v.urlPaths[id.Obj] = node.Rhs[0]
			} else {
				v.mutated[id.Obj] = true
			}
		}
	}
}

// Keep dynamic parameter positions for requests. A conflicting definition,
// however, must invalidate the entire expression. Otherwise two competing
// hosts could collapse into a path-only match against an unrelated service.
func (v goHTTPValues) path(x ast.Expr, static bool, depth int) (string, bool) {
	if depth > 12 {
		return "", false
	}
	switch expr := x.(type) {
	case *ast.BasicLit:
		value := goLiteral(expr)
		return value, expr.Kind == token.STRING && len(value) <= 4096
	case *ast.ParenExpr:
		return v.path(expr.X, static, depth+1)
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			left, leftOK := v.path(expr.X, static, depth+1)
			right, rightOK := v.path(expr.Y, static, depth+1)
			// A stringified ID after a path separator is a dynamic segment.
			// In the origin position String() needs a known URL instead.
			if !static && !rightOK && strings.HasSuffix(left, "/") {
				if call, ok := expr.Y.(*ast.CallExpr); ok && goCallName(call) == "String" && len(call.Args) == 0 {
					right, rightOK = "{}", true
				}
			}
			if !leftOK || !rightOK || len(left)+len(right) > 4096 {
				return "", false
			}
			return left + right, true
		}
	case *ast.Ident:
		if v.mutated[expr.Obj] {
			return "", false
		}
		if expr.Obj == nil || static && expr.Obj.Kind != ast.Con {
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
		if !static && len(expr.Args) == 0 {
			if sel, ok := expr.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "String" {
				return v.urlValue(sel.X, depth+1)
			}
		}
		if !static && len(expr.Args) > 0 {
			switch goCallName(expr) {
			case "Sprintf":
				format := v.constant(expr.Args[0])
				if format == "" {
					return "", false
				}
				origin := ""
				if strings.HasPrefix(format, "%s") || strings.HasPrefix(format, "%v") {
					if len(expr.Args) < 2 {
						return "", false
					}
					var ok bool
					origin, ok = v.path(expr.Args[1], false, depth+1)
					if !ok {
						return "", false
					}
					format = format[2:]
				}
				raw := origin + goFormatArg.ReplaceAllString(format, "{}")
				return raw, len(raw) <= 4096
			case "Getenv", "envOr":
				if key := goLiteral(expr.Args[0]); key != "" {
					return "{" + key + "}", true
				}
			}
		}
	case *ast.SelectorExpr:
		if id, ok := expr.X.(*ast.Ident); ok && id.Obj == nil {
			if imported := v.imports[id.Name]; imported != "" && imported != "net/http" {
				if value := v.index.constant(v.file, imported, expr.Sel.Name, v.aliases[id.Name]); value != "" {
					return value, true
				}
				return "", false
			}
		}
		if method := v.method(expr); method != "" {
			return method, true
		}
		if !static {
			key := v.fieldName(expr)
			if field, found := v.fields[key]; key != "" && found {
				if field == nil {
					return "", false
				}
				return v.path(field, false, depth+1)
			}
		}
	}
	return "{}", !static
}

func (v goHTTPValues) constant(expr ast.Expr) string {
	value, ok := v.path(expr, true, 0)
	if !ok || strings.Contains(value, "{}") {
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
	values := collectGoValues(file, sig.goRoutes, path, imports)
	var helpers map[*ast.Object]goRegistration
	if strings.Contains(content, "Handle") {
		helpers = values.registrations(file)
	}
	var requests map[string]goRequestHelper
	if strings.Contains(content, "NewRequest") && strings.Contains(content, "JoinPath") {
		requests = values.requestHelpers(file)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) == 0 {
			return true
		}
		line := fset.PositionFor(c.Pos(), false).Line
		name := goCallName(c)
		if sel, ok := c.Fun.(*ast.SelectorExpr); ok && len(requests) > 0 {
			if helper := requests[values.fieldName(sel)]; helper.method != "" && helper.index < len(c.Args) {
				if address, ok := goJoinURL(helper.base, values.constant(c.Args[helper.index])); ok {
					raw, env := splitOrigin(address)
					sig.addCall(helper.method, raw, env, fmt.Sprintf("%s:%d", path, line))
				}
				return true
			}
		}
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
			method, address = values.method(c.Args[1]), c.Args[2]
		case name == "NewRequest" && len(c.Args) >= 2:
			method, address = values.method(c.Args[0]), c.Args[1]
		case ast.IsExported(name) && isHTTPMethod(strings.ToUpper(name)):
			method = strings.ToUpper(name)
			raw := values.constant(c.Args[0])
			sel, ok := c.Fun.(*ast.SelectorExpr)
			client := ok && values.fromPackage(sel, "net/http")
			if !client && strings.HasPrefix(raw, "/") && len(c.Args) >= 2 {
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
				if verb := values.method(arg); verb != "" {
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
			if value, ok := values.path(address, false, 0); ok {
				raw, env := splitOrigin(value)
				sig.addCall(method, raw, env, fmt.Sprintf("%s:%d", path, line))
			}
		}
		return true
	})
	return content
}
