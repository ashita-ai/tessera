package discovery

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"net/url"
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
		line := file.PositionFor(pos, false).Line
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

type goRouteTemplate struct {
	methods   []string // fixed methods, or empty when methodIdx >= 0 or hasSpace
	methodIdx int      // param index for method, or -1
	pathIdx   int      // param index for path/segment, or -1
	prefix    string   // literal prefix before pathIdx arg
	suffix    string   // literal suffix after pathIdx arg
	hasSpace  bool     // true when prefix+arg+suffix carries "METHOD /path"
}

type goAppend struct {
	expr ast.Expr
	end  token.Pos
}

func goLiteral(x ast.Expr) string {
	if literal, ok := x.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		value, _ := strconv.Unquote(literal.Value)
		return value
	}
	return ""
}

func goUnwrapFun(fun ast.Expr) ast.Expr {
	switch f := fun.(type) {
	case *ast.IndexExpr:
		return f.X
	case *ast.IndexListExpr:
		return f.X
	default:
		return fun
	}
}

func goCallName(c *ast.CallExpr) string {
	switch f := goUnwrapFun(c.Fun).(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.Ident:
		return f.Name
	}
	return ""
}

func (v goHTTPValues) method(x ast.Expr) string {
	if id, ok := x.(*ast.Ident); ok && id.Obj != nil && len(v.subst) > 0 {
		if val, found := v.subst[id.Obj]; found && isHTTPMethod(val) {
			return val
		}
	}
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

var (
	goFormatArg = regexp.MustCompile(`%[-+0-9.#]*[sdvqxf]`)
	reGoEnvKey  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,}$`)
)

type urlFieldBlockKey struct {
	block *ast.BlockStmt
	field string
}

type goURLBuilder struct {
	baseIdx int      // param index for base URL, or -1 when bases is set
	pathIdx int      // param index for path
	bases   []string // fixed/field bases when baseIdx < 0
}

// Use the parser's file-local declaration identities for shadowing. This
// requires neither package loading nor following imports from the checkout.
type goHTTPValues struct {
	index                *goRouteIndex
	file                 string
	imports              map[string]string
	aliases              map[string]bool
	fields               map[string][]ast.Expr
	fieldMutated         map[string]bool
	fieldOriginMutated   map[string]bool
	fieldEnv             map[string]string
	urlPaths             map[*ast.Object]ast.Expr
	urlPathIsRaw         map[*ast.Object]bool
	urlFieldPaths        map[urlFieldBlockKey]ast.Expr
	urlFieldBlockMutated map[urlFieldBlockKey]bool
	curBlock             *ast.BlockStmt
	appends              map[*ast.Object][]goAppend
	envPrefix            map[*ast.Object]string
	mutated              map[*ast.Object]bool
	declBlock            map[*ast.Object]*ast.BlockStmt
	routeWrites          map[*ast.Object]bool
	routeLocals          bool
	ctorVars             map[*ast.Object]bool
	pathFuncs            map[string]string
	urlBuilders          map[string]goURLBuilder
	loopVars             map[*ast.Object][]string
	loopCalls            map[*ast.CallExpr]*ast.Object
	subst                map[*ast.Object]string
}

func collectGoValues(file *ast.File, index *goRouteIndex, filename string, imports map[string]string) goHTTPValues {
	v := goHTTPValues{
		index: index, file: filename, imports: imports, aliases: map[string]bool{},
		fields:               map[string][]ast.Expr{},
		fieldMutated:         map[string]bool{},
		fieldOriginMutated:   map[string]bool{},
		fieldEnv:             map[string]string{},
		urlPaths:             map[*ast.Object]ast.Expr{},
		urlPathIsRaw:         map[*ast.Object]bool{},
		urlFieldPaths:        map[urlFieldBlockKey]ast.Expr{},
		urlFieldBlockMutated: map[urlFieldBlockKey]bool{},
		appends:              map[*ast.Object][]goAppend{},
		envPrefix:            map[*ast.Object]string{},
		mutated:              map[*ast.Object]bool{},
		declBlock:            map[*ast.Object]*ast.BlockStmt{},
		ctorVars:             map[*ast.Object]bool{},
		pathFuncs:            map[string]string{},
		urlBuilders:          map[string]goURLBuilder{},
		loopVars:             map[*ast.Object][]string{},
		loopCalls:            map[*ast.CallExpr]*ast.Object{},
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
	// Pass 0: record block scopes for local declarations, direct statements,
	// constructor-created local variables, and package-level env/empty prefix vars.
	stmtBlock := map[*ast.AssignStmt]*ast.BlockStmt{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, id := range vs.Names {
				if id.Obj == nil {
					continue
				}
				if i < len(vs.Values) {
					if def, ok := v.envDefaultPrefix(vs.Values[i]); ok {
						v.envPrefix[id.Obj] = def
					} else if lit, isLit := vs.Values[i].(*ast.BasicLit); isLit && lit.Kind == token.STRING && goLiteral(lit) == "" {
						v.envPrefix[id.Obj] = ""
					}
				} else if typ, ok := vs.Type.(*ast.Ident); ok && typ.Name == "string" {
					v.envPrefix[id.Obj] = ""
				}
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		block, ok := n.(*ast.BlockStmt)
		if !ok {
			return true
		}
		for _, stmt := range block.List {
			switch s := stmt.(type) {
			case *ast.AssignStmt:
				stmtBlock[s] = block
				if s.Tok == token.DEFINE {
					for i, lhs := range s.Lhs {
						id, ok := lhs.(*ast.Ident)
						if !ok || id.Obj == nil {
							continue
						}
						v.declBlock[id.Obj] = block
						if i < len(s.Rhs) {
							if isGoLocalCtorExpr(s.Rhs[i]) {
								v.ctorVars[id.Obj] = true
							}
							if def, ok := v.envDefaultPrefix(s.Rhs[i]); ok {
								v.envPrefix[id.Obj] = def
							} else if lit, isLit := s.Rhs[i].(*ast.BasicLit); isLit && lit.Kind == token.STRING && goLiteral(lit) == "" {
								v.envPrefix[id.Obj] = ""
							}
						}
					}
				}
			case *ast.DeclStmt:
				if gen, ok := s.Decl.(*ast.GenDecl); ok && gen.Tok == token.VAR {
					for _, spec := range gen.Specs {
						vs, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for i, id := range vs.Names {
							if id.Obj == nil {
								continue
							}
							v.declBlock[id.Obj] = block
							if i < len(vs.Values) {
								if def, ok := v.envDefaultPrefix(vs.Values[i]); ok {
									v.envPrefix[id.Obj] = def
								} else if lit, isLit := vs.Values[i].(*ast.BasicLit); isLit && lit.Kind == token.STRING && goLiteral(lit) == "" {
									v.envPrefix[id.Obj] = ""
								}
							} else if typ, ok := vs.Type.(*ast.Ident); ok && typ.Name == "string" {
								v.envPrefix[id.Obj] = ""
							}
						}
					}
				}
			}
		}
		return true
	})

	// Client URL analysis can tolerate some writes (for example an
	// appended query). Server registrations need an unchanged binding.
	// Track by object so shadowed locals remain independent.
	routeWrite := func(x ast.Expr, stmt ast.Node) {
		id, ok := ast.Unparen(x).(*ast.Ident)
		if !ok || id.Obj == nil || id.Obj.Decl == stmt || v.declBlock[id.Obj] == nil {
			return
		}
		if v.routeWrites == nil {
			v.routeWrites = map[*ast.Object]bool{}
		}
		v.routeWrites[id.Obj] = true
	}
	// Pass 1: collect writes, composite literal fields, mustMapEnv calls, and slice range loops.
	var rangeStmts []*ast.RangeStmt
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				routeWrite(lhs, node)
			}
			v.recordWrite(node, stmtBlock[node])
		case *ast.UnaryExpr:
			if node.Op == token.AND {
				routeWrite(node.X, node)
			}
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
					v.fields[key] = append(v.fields[key], kv.Value)
				}
			}
		case *ast.CallExpr:
			v.recordEnvMapCall(node)
		case *ast.RangeStmt:
			if node.Tok == token.ASSIGN {
				routeWrite(node.Key, node)
				routeWrite(node.Value, node)
			}
			rangeStmts = append(rangeStmts, node)
		}
		return true
	})

	// Pass 2: resolve string-slice range loops after all mutations are known.
	for _, node := range rangeStmts {
		id, ok := node.Value.(*ast.Ident)
		if !ok || id.Obj == nil || node.Tok != token.DEFINE || v.mutated[id.Obj] {
			continue
		}
		items := v.stringSliceElements(node.X)
		if len(items) == 0 {
			continue
		}
		v.loopVars[id.Obj] = items
		// Only direct statements in the loop body apply to every
		// item. A nested condition may restrict the set further.
		for _, stmt := range node.Body.List {
			direct, ok := stmt.(*ast.ExprStmt)
			if !ok {
				continue
			}
			if call, ok := direct.X.(*ast.CallExpr); ok {
				v.loopCalls[call] = id.Obj
			}
		}
	}

	// Pass 3: collect single-return same-file path helper functions.
	v.collectPathFuncs(file)
	return v
}

func isGoLocalCtorExpr(expr ast.Expr) bool {
	if addr, ok := expr.(*ast.UnaryExpr); ok && addr.Op == token.AND {
		_, ok := addr.X.(*ast.CompositeLit)
		return ok
	}
	if _, ok := expr.(*ast.CompositeLit); ok {
		return true
	}
	if call, ok := expr.(*ast.CallExpr); ok {
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "new" && id.Obj == nil && len(call.Args) == 1 {
			return true
		}
	}
	return false
}

// Recognize mustMapEnv(&svc.shippingAddr, "SHIPPING_ADDR") and similar env-binding helpers.
func (v goHTTPValues) recordEnvMapCall(call *ast.CallExpr) {
	if len(call.Args) != 2 {
		return
	}
	name := strings.ToLower(goCallName(call))
	if !strings.Contains(name, "env") {
		return
	}
	addr, ok := call.Args[0].(*ast.UnaryExpr)
	if !ok || addr.Op != token.AND {
		return
	}
	sel, ok := addr.X.(*ast.SelectorExpr)
	if !ok {
		return
	}
	envKey := goLiteral(call.Args[1])
	if !reGoEnvKey.MatchString(envKey) {
		return
	}
	fieldKey := v.fieldName(sel)
	if fieldKey == "" {
		return
	}
	if prev := v.fieldEnv[fieldKey]; prev != "" && prev != envKey {
		v.fieldMutated[fieldKey] = true
		delete(v.fieldEnv, fieldKey)
		return
	}
	v.fieldEnv[fieldKey] = envKey
}

func (v goHTTPValues) directEnvKey(expr ast.Expr) string {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return ""
	}
	switch goCallName(call) {
	case "Getenv", "envOr":
		key := goLiteral(call.Args[0])
		if reGoEnvKey.MatchString(key) {
			return key
		}
	}
	return ""
}

// Recognize os.Getenv("KEY") (default "") or envOr("KEY", "/default") for runtime route prefixes.
func (v goHTTPValues) envDefaultPrefix(expr ast.Expr) (string, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return "", false
	}
	switch goCallName(call) {
	case "Getenv":
		if len(call.Args) == 1 && goLiteral(call.Args[0]) != "" {
			return "", true
		}
	case "envOr":
		if len(call.Args) == 2 && goLiteral(call.Args[0]) != "" {
			if lit, isLit := call.Args[1].(*ast.BasicLit); isLit && lit.Kind == token.STRING {
				def := goLiteral(lit)
				if def == "" || strings.HasPrefix(def, "/") {
					return def, true
				}
			}
		}
	}
	return "", false
}

func (v goHTTPValues) stringSliceElements(expr ast.Expr) []string {
	var list *ast.CompositeLit
	switch x := expr.(type) {
	case *ast.CompositeLit:
		list = x
	case *ast.Ident:
		if x.Obj == nil || v.mutated[x.Obj] {
			return nil
		}
		switch d := x.Obj.Decl.(type) {
		case *ast.ValueSpec:
			if len(d.Names) == 1 && len(d.Values) == 1 {
				list, _ = d.Values[0].(*ast.CompositeLit)
			}
		case *ast.AssignStmt:
			if len(d.Lhs) == 1 && len(d.Rhs) == 1 && d.Tok == token.DEFINE {
				list, _ = d.Rhs[0].(*ast.CompositeLit)
			}
		}
	}
	if list == nil || len(list.Elts) == 0 || len(list.Elts) > 32 {
		return nil
	}
	array, ok := list.Type.(*ast.ArrayType)
	if !ok {
		return nil
	}
	if typ, ok := array.Elt.(*ast.Ident); !ok || typ.Name != "string" {
		return nil
	}
	items := make([]string, 0, len(list.Elts))
	for _, item := range list.Elts {
		val := v.constant(item)
		if val == "" {
			return nil
		}
		items = append(items, val)
	}
	return items
}

// Collect single-return same-file helper functions returning a deterministic
// path string (e.g. func itemPath(id string) string { return "/internal/items/" + id + "/status" }).
func (v goHTTPValues) collectPathFuncs(file *ast.File) {
	duplicates := map[string]bool{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Type.Results == nil || fn.Type.Results.NumFields() != 1 {
			continue
		}
		resType, ok := fn.Type.Results.List[0].Type.(*ast.Ident)
		if !ok || resType.Name != "string" {
			continue
		}
		key := fn.Name.Name
		if fn.Recv != nil {
			if len(fn.Recv.List) != 1 {
				continue
			}
			typ := localTypeName(fn.Recv.List[0].Type)
			if typ == "" {
				continue
			}
			key = typ + "." + fn.Name.Name
		}
		if _, exists := v.pathFuncs[key]; exists {
			duplicates[key] = true
			delete(v.pathFuncs, key)
			continue
		}
		if duplicates[key] {
			continue
		}
		var ret *ast.ReturnStmt
		count := 0
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if _, nested := n.(*ast.FuncLit); nested {
				return false
			}
			if r, ok := n.(*ast.ReturnStmt); ok {
				ret, count = r, count+1
			}
			return true
		})
		if count != 1 || len(ret.Results) != 1 {
			continue
		}
		// Require the single return to be a direct statement of fn.Body.List.
		directRet := false
		for _, stmt := range fn.Body.List {
			if stmt == ret {
				directRet = true
				break
			}
		}
		if !directRet {
			continue
		}
		if b, ok := v.extractURLBuilder(fn, ret.Results[0]); ok {
			v.urlBuilders[key] = b
			continue
		}
		val, ok := v.path(ret.Results[0], false, 0)
		if !ok || val == "" || val == "/" || val == "{}" || val == "/{}" {
			continue
		}
		raw, env := splitOrigin(val)
		if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") || env != "" {
			v.pathFuncs[key] = val
		}
	}
}

// isQueryOnlyAppend reports whether rhs is a string expression whose leading
// literal starts with "?" or "&" (query parameters that do not alter the route path).
func (v goHTTPValues) isQueryOnlyAppend(expr ast.Expr) bool {
	terms := flattenAdd(expr)
	if len(terms) == 0 {
		return false
	}
	first := v.constant(terms[0])
	return strings.HasPrefix(first, "?") || strings.HasPrefix(first, "&")
}

// A single unconditional Path write after parsing a URL can establish the
// endpoint. Same-block string appends extend local paths. Other rewrites invalidate.
func (v goHTTPValues) recordWrite(node *ast.AssignStmt, block *ast.BlockStmt) {
	if len(node.Lhs) == 1 && len(node.Rhs) == 1 {
		if id, ok := node.Lhs[0].(*ast.Ident); ok && id.Obj != nil && id.Obj.Decl != node {
			sameBlock := block != nil && v.declBlock[id.Obj] == block
			if sameBlock && node.Tok == token.ADD_ASSIGN {
				if len(v.appends[id.Obj]) < 8 {
					v.appends[id.Obj] = append(v.appends[id.Obj], goAppend{expr: node.Rhs[0], end: node.End()})
					return
				}
			}
			if sameBlock && node.Tok == token.ASSIGN {
				if bin, ok := node.Rhs[0].(*ast.BinaryExpr); ok && bin.Op == token.ADD {
					if lhsID, ok := bin.X.(*ast.Ident); ok && lhsID.Obj == id.Obj && len(v.appends[id.Obj]) < 8 {
						v.appends[id.Obj] = append(v.appends[id.Obj], goAppend{expr: bin.Y, end: node.End()})
						return
					}
				}
			}
			// A conditional query-only append (e.g. `if cursor != "" { reqPath += "?cursor=" + cursor }`)
			// does not change the route path.
			if !sameBlock && node.Tok == token.ADD_ASSIGN && v.isQueryOnlyAppend(node.Rhs[0]) {
				return
			}
			if !sameBlock && node.Tok == token.ASSIGN {
				if bin, ok := node.Rhs[0].(*ast.BinaryExpr); ok && bin.Op == token.ADD {
					if lhsID, ok := bin.X.(*ast.Ident); ok && lhsID.Obj == id.Obj && v.isQueryOnlyAppend(bin.Y) {
						return
					}
				}
			}
			if node.Tok == token.ASSIGN {
				if def, ok := v.envDefaultPrefix(node.Rhs[0]); ok {
					if prev, seen := v.envPrefix[id.Obj]; seen && prev != "" && prev != def {
						v.mutated[id.Obj] = true
						delete(v.envPrefix, id.Obj)
					} else {
						v.envPrefix[id.Obj] = def
					}
					return
				}
			}
			v.mutated[id.Obj] = true
			delete(v.envPrefix, id.Obj)
			return
		}
		if sel, ok := node.Lhs[0].(*ast.SelectorExpr); ok {
			switch sel.Sel.Name {
			case "Path", "RawPath", "Host", "Scheme", "Opaque", "User":
				if field, ok := sel.X.(*ast.SelectorExpr); ok {
					fieldKey := v.fieldName(field)
					v.fieldMutated[fieldKey] = true
					if sel.Sel.Name != "Path" && sel.Sel.Name != "RawPath" {
						v.fieldOriginMutated[fieldKey] = true
					}
					if block != nil && fieldKey != "" && (sel.Sel.Name == "Path" || sel.Sel.Name == "RawPath") &&
						(node.Tok == token.ASSIGN || node.Tok == token.ADD_ASSIGN) {
						bk := urlFieldBlockKey{block: block, field: fieldKey}
						rhs := node.Rhs[0]
						if node.Tok == token.ADD_ASSIGN {
							rhs = &ast.BinaryExpr{X: sel, Op: token.ADD, Y: node.Rhs[0]}
						}
						if sel.Sel.Name == "Path" {
							if v.urlFieldPaths[bk] == nil {
								v.urlFieldPaths[bk] = rhs
							} else {
								v.urlFieldBlockMutated[bk] = true
							}
						} else if v.urlFieldPaths[bk] == nil {
							v.urlFieldPaths[bk] = rhs
						}
					} else if block != nil && fieldKey != "" {
						v.urlFieldBlockMutated[urlFieldBlockKey{block: block, field: fieldKey}] = true
					}
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Obj != nil {
					sameBlock := block != nil && v.declBlock[id.Obj] == block
					rhs := node.Rhs[0]
					if node.Tok == token.ADD_ASSIGN {
						rhs = &ast.BinaryExpr{X: sel, Op: token.ADD, Y: node.Rhs[0]}
					}
					if sel.Sel.Name == "Path" && sameBlock && (node.Tok == token.ASSIGN || node.Tok == token.ADD_ASSIGN) &&
						(v.urlPaths[id.Obj] == nil || v.urlPathIsRaw[id.Obj]) {
						v.urlPaths[id.Obj] = rhs
						v.urlPathIsRaw[id.Obj] = false
					} else if sel.Sel.Name == "RawPath" && sameBlock && node.Tok == token.ASSIGN {
						// Setting RawPath alongside Path keeps the Path value; setting only RawPath establishes it.
						if v.urlPaths[id.Obj] == nil {
							v.urlPaths[id.Obj] = rhs
							v.urlPathIsRaw[id.Obj] = true
						}
					} else {
						v.mutated[id.Obj] = true
					}
				}
				return
			}
			key := v.fieldName(sel)
			if key != "" && node.Tok == token.ASSIGN {
				if v.directEnvKey(node.Rhs[0]) != "" {
					v.fields[key] = append(v.fields[key], node.Rhs[0])
					return
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Obj != nil && v.ctorVars[id.Obj] && block != nil && v.declBlock[id.Obj] == block {
					v.fields[key] = append(v.fields[key], node.Rhs[0])
					return
				}
			}
			if key != "" {
				v.fieldMutated[key] = true
				v.fieldOriginMutated[key] = true
			}
			return
		}
	}
	for _, lhs := range node.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Obj != nil && id.Obj.Decl != node {
			v.mutated[id.Obj] = true
			delete(v.envPrefix, id.Obj)
		}
		sel, ok := lhs.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		if key := v.fieldName(sel); key != "" {
			v.fieldMutated[key] = true
			v.fieldOriginMutated[key] = true
		}
		switch sel.Sel.Name {
		case "Path", "RawPath", "Host", "Scheme", "Opaque", "User":
			if field, ok := sel.X.(*ast.SelectorExpr); ok {
				fk := v.fieldName(field)
				v.fieldMutated[fk] = true
				v.fieldOriginMutated[fk] = true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Obj != nil {
				v.mutated[id.Obj] = true
			}
		}
	}
}

// Resolve all candidate request URLs (expanding multi-constructor struct fields).
func (v goHTTPValues) paths(x ast.Expr, depth int) ([]string, bool) {
	if depth > 12 {
		return nil, false
	}
	switch expr := x.(type) {
	case *ast.ParenExpr:
		return v.paths(expr.X, depth+1)
	case *ast.SelectorExpr:
		if id, ok := expr.X.(*ast.Ident); ok && id.Obj == nil {
			if imported := v.imports[id.Name]; imported != "" && imported != "net/http" {
				if value := v.index.constant(v.file, imported, expr.Sel.Name, v.aliases[id.Name]); value != "" {
					return []string{value}, true
				}
				return nil, false
			}
		}
		if method := v.method(expr); method != "" {
			return []string{method}, true
		}
		key := v.fieldName(expr)
		if key != "" && (len(v.fields[key]) > 0 || v.fieldEnv[key] != "" || v.fieldMutated[key]) {
			return v.fieldValues(key, false, depth+1)
		}
		return []string{"{}"}, true
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			lefts, leftOK := v.paths(expr.X, depth+1)
			rights, rightOK := v.paths(expr.Y, depth+1)
			if !rightOK && len(lefts) > 0 {
				if call, ok := expr.Y.(*ast.CallExpr); ok && goCallName(call) == "String" && len(call.Args) == 0 {
					allSlash := true
					for _, l := range lefts {
						if !strings.HasSuffix(l, "/") {
							allSlash = false
							break
						}
					}
					if allSlash {
						rights, rightOK = []string{"{}"}, true
					}
				}
			}
			if !leftOK || !rightOK || len(lefts)*len(rights) > 16 {
				return nil, false
			}
			var out []string
			for _, l := range lefts {
				for _, r := range rights {
					if len(l)+len(r) > 4096 {
						return nil, false
					}
					if (l == "http://" || l == "https://") && strings.HasPrefix(r, "{") && !strings.HasPrefix(r, "{}") {
						out = append(out, r)
					} else {
						out = append(out, l+r)
					}
				}
			}
			return out, len(out) > 0
		}
	case *ast.CallExpr:
		if len(expr.Args) == 0 {
			if sel, ok := expr.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "String" {
				return v.urlValues(sel.X, depth+1)
			}
		}
		if built, ok := v.evalURLBuilderCall(expr, depth+1); ok {
			return built, true
		}
		if len(expr.Args) > 0 && goCallName(expr) == "Sprintf" {
			format := v.constant(expr.Args[0])
			if format == "" {
				return nil, false
			}
			schemeEnv := ""
			if strings.HasPrefix(format, "http://%s") || strings.HasPrefix(format, "http://%v") {
				schemeEnv = format[:9]
			} else if strings.HasPrefix(format, "https://%s") || strings.HasPrefix(format, "https://%v") {
				schemeEnv = format[:10]
			}
			if schemeEnv != "" {
				if len(expr.Args) < 2 {
					return nil, false
				}
				origins, ok := v.paths(expr.Args[1], depth+1)
				if !ok || len(origins) == 0 {
					return nil, false
				}
				rest := goFormatArg.ReplaceAllString(format[len(schemeEnv):], "{}")
				var out []string
				for _, o := range origins {
					if !strings.HasPrefix(o, "{") || strings.HasPrefix(o, "{}") || len(o)+len(rest) > 4096 {
						return nil, false
					}
					out = append(out, o+rest)
				}
				return out, true
			}
			if strings.HasPrefix(format, "%s") || strings.HasPrefix(format, "%v") {
				if len(expr.Args) < 2 {
					return nil, false
				}
				origins, ok := v.paths(expr.Args[1], depth+1)
				if !ok || len(origins) == 0 {
					return nil, false
				}
				rest := goFormatArg.ReplaceAllString(format[2:], "{}")
				var out []string
				for _, o := range origins {
					if len(o)+len(rest) > 4096 {
						return nil, false
					}
					out = append(out, o+rest)
				}
				return out, true
			}
		}
	}
	single, ok := v.path(x, false, depth)
	if !ok {
		return nil, false
	}
	return []string{single}, true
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
			if !static && (left == "http://" || left == "https://") && strings.HasPrefix(right, "{") && !strings.HasPrefix(right, "{}") {
				return right, true
			}
			return left + right, true
		}
	case *ast.Ident:
		if expr.Obj != nil && len(v.subst) > 0 {
			if val, found := v.subst[expr.Obj]; found {
				return val, true
			}
		}
		if v.mutated[expr.Obj] {
			return "", false
		}
		if expr.Obj == nil {
			break
		}
		if static && expr.Obj.Kind != ast.Con && (!v.routeLocals || v.declBlock[expr.Obj] == nil || v.routeWrites[expr.Obj]) {
			break
		}
		var base string
		var ok bool
		resolved := false
		switch d := expr.Obj.Decl.(type) {
		case *ast.ValueSpec:
			if len(d.Names) == 1 && len(d.Values) == 1 {
				base, ok = v.path(d.Values[0], static, depth+1)
				resolved = true
			}
		case *ast.AssignStmt:
			if len(d.Lhs) == 1 && len(d.Rhs) == 1 && d.Tok == token.DEFINE {
				base, ok = v.path(d.Rhs[0], static, depth+1)
				resolved = true
			}
		}
		if !resolved {
			return "{}", !static
		}
		if !ok {
			return "", false
		}
		if !static && len(v.appends[expr.Obj]) > 0 {
			for _, app := range v.appends[expr.Obj] {
				if app.end >= expr.Pos() {
					break
				}
				seg, segOK := v.path(app.expr, false, depth+1)
				if !segOK || len(base)+len(seg) > 4096 {
					return "", false
				}
				base += seg
			}
		}
		return base, true
	case *ast.CallExpr:
		if !static && len(expr.Args) == 0 {
			if sel, ok := expr.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "String" {
				return v.urlValue(sel.X, depth+1)
			}
		}
		if !static {
			// Check same-file or same-package path-returning helper functions.
			switch fun := goUnwrapFun(expr.Fun).(type) {
			case *ast.Ident:
				if p, ok := v.pathFuncs[fun.Name]; ok {
					return p, true
				}
				if p := v.index.samePackagePathFunc(v.file, fun.Name); p != "" {
					return p, true
				}
			case *ast.SelectorExpr:
				if key := v.fieldName(fun); key != "" {
					if p, ok := v.pathFuncs[key]; ok {
						return p, true
					}
					if p := v.index.samePackagePathFunc(v.file, key); p != "" {
						return p, true
					}
				}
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
				if strings.HasPrefix(format, "http://%s") || strings.HasPrefix(format, "http://%v") {
					if len(expr.Args) < 2 {
						return "", false
					}
					var ok bool
					origin, ok = v.path(expr.Args[1], false, depth+1)
					if !ok || !strings.HasPrefix(origin, "{") || strings.HasPrefix(origin, "{}") {
						return "", false
					}
					format = format[9:]
				} else if strings.HasPrefix(format, "https://%s") || strings.HasPrefix(format, "https://%v") {
					if len(expr.Args) < 2 {
						return "", false
					}
					var ok bool
					origin, ok = v.path(expr.Args[1], false, depth+1)
					if !ok || !strings.HasPrefix(origin, "{") || strings.HasPrefix(origin, "{}") {
						return "", false
					}
					format = format[10:]
				} else if strings.HasPrefix(format, "%s") || strings.HasPrefix(format, "%v") {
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
			case "Join":
				if sel, ok := expr.Fun.(*ast.SelectorExpr); ok && v.fromPackage(sel, "path") {
					if joined, ok := v.joinPathArgs(expr.Args, depth+1); ok {
						return joined, true
					}
				}
			case "TrimRight", "TrimSuffix":
				if sel, ok := expr.Fun.(*ast.SelectorExpr); ok && v.fromPackage(sel, "strings") && len(expr.Args) == 2 && goLiteral(expr.Args[1]) == "/" {
					if base, ok := v.path(expr.Args[0], false, depth+1); ok {
						return strings.TrimRight(base, "/"), true
					}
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
			if key != "" && (len(v.fields[key]) > 0 || v.fieldEnv[key] != "" || v.fieldMutated[key]) {
				vals, ok := v.fieldValues(key, false, depth+1)
				if !ok || len(vals) != 1 {
					return "", false
				}
				return vals[0], true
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

// Resolve a server route expression, allowing an unmutated env-default prefix
// variable (e.g. `var baseUrl = os.Getenv("BASE_URL")`) ONLY when concatenated
// with a static literal path containing "/".
func (v goHTTPValues) routePath(expr ast.Expr) string {
	// The receiver is a copy. Allow only block-local, single-definition
	// values whose complete initializer resolves under static rules.
	v.routeLocals = true
	if c := v.constant(expr); c != "" {
		return c
	}
	terms := flattenAdd(expr)
	if len(terms) < 2 || len(terms) > 12 {
		return ""
	}
	var b strings.Builder
	hasSlashLiteral := false
	for _, term := range terms {
		if c := v.constant(term); c != "" {
			if strings.Contains(c, "/") {
				hasSlashLiteral = true
			}
			b.WriteString(c)
			continue
		}
		if id, ok := term.(*ast.Ident); ok && id.Obj != nil && !v.mutated[id.Obj] {
			if def, found := v.envPrefix[id.Obj]; found {
				b.WriteString(def)
				continue
			}
		}
		return ""
	}
	if !hasSlashLiteral {
		return ""
	}
	res := b.String()
	if len(res) > 4096 {
		return ""
	}
	return res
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
	method, route, ok := strings.Cut(v.routePath(expr), " ")
	if !ok || !isHTTPMethod(method) {
		return nil, ""
	}
	return []string{method}, route
}

// Extract gorilla/mux `.Methods(...)` calls chained onto HandleFunc/Handle or Path().HandlerFunc().
func (v goHTTPValues) muxMethodsCall(c *ast.CallExpr) (methods []string, routeExpr ast.Expr, handler ast.Expr, ok bool) {
	sel, isSel := c.Fun.(*ast.SelectorExpr)
	if !isSel || sel.Sel.Name != "Methods" || len(c.Args) == 0 {
		return nil, nil, nil, false
	}
	inner, isCall := sel.X.(*ast.CallExpr)
	if !isCall || len(inner.Args) == 0 {
		return nil, nil, nil, false
	}
	innerName := goCallName(inner)
	switch innerName {
	case "HandleFunc", "Handle":
		if len(inner.Args) < 2 {
			return nil, nil, nil, false
		}
		routeExpr, handler = inner.Args[0], inner.Args[1]
	case "HandlerFunc", "Handler":
		if innerSel, ok := inner.Fun.(*ast.SelectorExpr); ok {
			if pathCall, ok := innerSel.X.(*ast.CallExpr); ok && goCallName(pathCall) == "Path" && len(pathCall.Args) == 1 {
				routeExpr, handler = pathCall.Args[0], inner.Args[0]
			}
		}
	}
	if routeExpr == nil {
		return nil, nil, nil, false
	}
	for _, arg := range c.Args {
		m := v.method(arg)
		if m == "" {
			return nil, nil, nil, false
		}
		methods = append(methods, m)
	}
	return methods, routeExpr, handler, len(methods) > 0
}

// Some routers wrap HandleFunc("POST "+path, ...) or HandleFunc("POST /v1/"+seg+"/enroll", ...)
// in a local, same-package, or imported registration helper (up to 2 hops).
func (v goHTTPValues) registrations(file *ast.File) map[string][]goRouteTemplate {
	out := map[string][]goRouteTemplate{}
	var funcs []*ast.FuncDecl
	keys := map[*ast.FuncDecl]string{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		key := fn.Name.Name
		if fn.Recv != nil {
			if len(fn.Recv.List) != 1 {
				continue
			}
			typ := localTypeName(fn.Recv.List[0].Type)
			if typ == "" {
				continue
			}
			key = typ + "." + fn.Name.Name
		}
		keys[fn] = key
		funcs = append(funcs, fn)
	}
	// Pass 1 (Hop 1): direct mux/router registrations inside helper functions.
	for _, fn := range funcs {
		key := keys[fn]
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if _, nested := n.(*ast.FuncLit); nested {
				return false
			}
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) == 0 {
				return true
			}
			if methods, routeExpr, _, ok := v.muxMethodsCall(c); ok {
				if pidx, pre, suf, ok := v.extractLinearParam(fn, routeExpr); ok {
					out[key] = append(out[key], goRouteTemplate{
						methods: methods, methodIdx: -1, pathIdx: pidx, prefix: pre, suffix: suf,
					})
				}
				return false
			}
			name := goCallName(c)
			if (name == "HandleFunc" || name == "Handle") && len(c.Args) >= 2 {
				if tmpl, ok := v.extractHandleTemplate(fn, c.Args[0]); ok {
					out[key] = append(out[key], tmpl)
				}
				return true
			}
			if ast.IsExported(name) && isHTTPMethod(strings.ToUpper(name)) && len(c.Args) >= 2 {
				if sel, ok := c.Fun.(*ast.SelectorExpr); !ok || !v.fromPackage(sel, "net/http") {
					if pidx, pre, suf, ok := v.extractLinearParam(fn, c.Args[0]); ok && (pre == "" || strings.HasPrefix(pre, "/")) {
						out[key] = append(out[key], goRouteTemplate{
							methods: []string{strings.ToUpper(name)}, methodIdx: -1, pathIdx: pidx, prefix: pre, suffix: suf,
						})
					}
				}
			}
			return true
		})
	}
	// Pass 2 (Hop 2): helpers calling a Hop-1 helper.
	hop1 := map[string][]goRouteTemplate{}
	for k, list := range out {
		hop1[k] = append([]goRouteTemplate(nil), list...)
	}
	for _, fn := range funcs {
		key := keys[fn]
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if _, nested := n.(*ast.FuncLit); nested {
				return false
			}
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) == 0 {
				return true
			}
			var inner []goRouteTemplate
			switch fun := goUnwrapFun(c.Fun).(type) {
			case *ast.Ident:
				inner = hop1[fun.Name]
			case *ast.SelectorExpr:
				if fk := v.fieldName(fun); fk != "" {
					inner = hop1[fk]
				}
			}
			for _, tmpl := range inner {
				if composed, ok := v.composeRouteTemplate(fn, c, tmpl); ok {
					out[key] = append(out[key], composed)
				}
			}
			return true
		})
	}
	return out
}

func (v goHTTPValues) extractHandleTemplate(fn *ast.FuncDecl, expr ast.Expr) (goRouteTemplate, bool) {
	terms := flattenAdd(expr)
	if len(terms) == 0 || len(terms) > 8 {
		return goRouteTemplate{}, false
	}
	var methodIdx = -1
	var pathIdx = -1
	var methodPos = -1
	var pathPos = -1
	for i, t := range terms {
		id, ok := t.(*ast.Ident)
		if !ok || v.mutated[id.Obj] {
			continue
		}
		pidx, isParam := goParamIndex(fn, id.Obj)
		if !isParam {
			continue
		}
		if i == 0 && len(terms) >= 2 && strings.HasPrefix(v.constant(terms[1]), " ") && methodPos < 0 {
			methodPos, methodIdx = i, pidx
		} else if pathPos < 0 {
			pathPos, pathIdx = i, pidx
		} else {
			return goRouteTemplate{}, false
		}
	}
	if pathPos < 0 && methodPos < 0 {
		return goRouteTemplate{}, false
	}
	// Case A: method param + fixed or parameterized path (e.g. method + " " + path, or method + " /v1/" + item)
	if methodPos == 0 {
		var preBuf, sufBuf strings.Builder
		for i := 1; i < len(terms); i++ {
			if i == pathPos {
				continue
			}
			c := v.constant(terms[i])
			if c == "" {
				return goRouteTemplate{}, false
			}
			if pathPos < 0 || i < pathPos {
				preBuf.WriteString(c)
			} else {
				sufBuf.WriteString(c)
			}
		}
		pre, ok := strings.CutPrefix(preBuf.String(), " ")
		if !ok {
			return goRouteTemplate{}, false
		}
		return goRouteTemplate{methodIdx: methodIdx, pathIdx: pathIdx, prefix: pre, suffix: sufBuf.String()}, true
	}
	// Case B: single bare pattern param `mux.HandleFunc(pattern, h)`
	if len(terms) == 1 {
		return goRouteTemplate{methodIdx: -1, pathIdx: pathIdx, hasSpace: true}, true
	}
	// Case C: literal method + prefix + param + suffix (e.g. "POST " + path, or "POST /internal/" + host + "/enroll")
	var preBuf, sufBuf strings.Builder
	for i := 0; i < pathPos; i++ {
		c := v.constant(terms[i])
		if c == "" {
			return goRouteTemplate{}, false
		}
		preBuf.WriteString(c)
	}
	for i := pathPos + 1; i < len(terms); i++ {
		c := v.constant(terms[i])
		if c == "" {
			return goRouteTemplate{}, false
		}
		sufBuf.WriteString(c)
	}
	method, rest, ok := strings.Cut(preBuf.String(), " ")
	if !ok || !isHTTPMethod(method) {
		return goRouteTemplate{}, false
	}
	return goRouteTemplate{
		methods: []string{method}, methodIdx: -1, pathIdx: pathIdx, prefix: rest, suffix: sufBuf.String(),
	}, true
}

func (v goHTTPValues) composeRouteTemplate(fn *ast.FuncDecl, c *ast.CallExpr, inner goRouteTemplate) (goRouteTemplate, bool) {
	out := goRouteTemplate{
		methods:   inner.methods,
		methodIdx: -1,
		pathIdx:   -1,
		prefix:    inner.prefix,
		suffix:    inner.suffix,
		hasSpace:  inner.hasSpace,
	}
	if inner.methodIdx >= 0 {
		if inner.methodIdx >= len(c.Args) {
			return goRouteTemplate{}, false
		}
		arg := c.Args[inner.methodIdx]
		if m := v.method(arg); m != "" {
			out.methods = []string{m}
		} else if id, ok := arg.(*ast.Ident); ok && !v.mutated[id.Obj] {
			if idx, ok := goParamIndex(fn, id.Obj); ok {
				out.methodIdx = idx
			} else {
				return goRouteTemplate{}, false
			}
		} else {
			return goRouteTemplate{}, false
		}
	}
	if inner.pathIdx >= 0 {
		if inner.pathIdx >= len(c.Args) {
			return goRouteTemplate{}, false
		}
		arg := c.Args[inner.pathIdx]
		if pidx, pre, suf, ok := v.extractLinearParam(fn, arg); ok {
			out.pathIdx = pidx
			out.prefix = inner.prefix + pre
			out.suffix = suf + inner.suffix
		} else if fixed := v.routePath(arg); fixed != "" {
			out.prefix = inner.prefix + fixed + inner.suffix
			out.suffix = ""
		} else {
			return goRouteTemplate{}, false
		}
	}
	if out.pathIdx < 0 && out.methodIdx < 0 {
		return goRouteTemplate{}, false
	}
	return out, true
}

// goSource lives for one file in one service. HTTP may have already parsed
// all declarations needed by queue and workflow discovery. Imports-only
// syntax and incomplete edits cannot supply those declarations.
type goSource struct {
	path, content string
	full          *ast.File
	tried         bool
}

func (s *goSource) declarations() *ast.File {
	if !s.tried {
		s.tried = true
		if file, err := parser.ParseFile(token.NewFileSet(), s.path, s.content, parser.SkipObjectResolution); err == nil {
			s.full = file
		}
	}
	return s.full
}

func analyzeGoHTTP(sig *codeSignals, path, content string) string {
	return (&goSource{path: path, content: content}).http(sig, nil)
}

func (s *goSource) http(sig *codeSignals, history map[string]bool) string {
	path, content := s.path, s.content
	httpSource := strings.Contains(content, "http") || strings.Contains(content, ginPackage) || strings.Contains(content, "Handle") || strings.Contains(content, "Getenv") ||
		strings.Contains(content, "Env(") || strings.Contains(content, "mux") || strings.Contains(content, "url.Parse") ||
		strings.Contains(content, `"/`) || reGoFramework.MatchString(content)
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
	if err == nil && mode&parser.ImportsOnly == 0 {
		s.full = file
		s.tried = true
	}
	if err != nil && inspect {
		sig.responses.incompleteFile(path)
	}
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
	if history != nil && strings.Contains(content, "ResponseWriter") {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				branches, _ := goErrorBranches(fset, fn, goHandlerFactory(fn, imports), imports)
				for _, branch := range branches {
					history[fmt.Sprintf("branch:%s:%s:%d", fn.Name.Name, branch.Error, branch.Status)] = true
				}
			}
		}
	}
	if !httpSource {
		return content
	}
	firstCall := len(sig.calls)
	values := collectGoValues(file, sig.goRoutes, path, imports)
	hasGin := hasImportPrefix(imports, ginPackage)
	var helpers map[string][]goRouteTemplate
	if strings.Contains(content, "Handle") || strings.Contains(content, "Methods") || reGoFramework.MatchString(content) {
		helpers = values.registrations(file)
	}
	var requests map[string]goRequestHelper
	if strings.Contains(content, "NewRequest") || sig.goRoutes != nil {
		requests = values.requestHelpers(file)
	}

	lookupRouteHelper := func(c *ast.CallExpr) []goRouteTemplate {
		switch fun := goUnwrapFun(c.Fun).(type) {
		case *ast.Ident:
			if list := helpers[fun.Name]; len(list) > 0 {
				return list
			}
			if list := sig.goRoutes.samePackageRouteHelpers(path, fun.Name); len(list) > 0 {
				return list
			}
		case *ast.SelectorExpr:
			if id, ok := fun.X.(*ast.Ident); ok && id.Obj == nil {
				if imported := values.imports[id.Name]; imported != "" && imported != "net/http" {
					if list := sig.goRoutes.importedRouteHelpers(path, imported, fun.Sel.Name, values.aliases[id.Name]); len(list) > 0 {
						return list
					}
				}
			}
			if key := values.fieldName(fun); key != "" {
				if list := helpers[key]; len(list) > 0 {
					return list
				}
				if list := sig.goRoutes.samePackageRouteHelpers(path, key); len(list) > 0 {
					return list
				}
			}
		}
		return nil
	}

	lookupRequestHelper := func(c *ast.CallExpr) (goRequestHelper, bool) {
		switch fun := goUnwrapFun(c.Fun).(type) {
		case *ast.SelectorExpr:
			if key := values.fieldName(fun); key != "" {
				if h, ok := requests[key]; ok && h.valid() {
					return h, true
				}
				if h, ok := sig.goRoutes.samePackageRequestHelper(path, key); ok && h.valid() {
					return h, true
				}
			}
		case *ast.Ident:
			if h, ok := requests[fun.Name]; ok && h.valid() {
				return h, true
			}
			if h, ok := sig.goRoutes.samePackageRequestHelper(path, fun.Name); ok && h.valid() {
				return h, true
			}
		}
		return goRequestHelper{}, false
	}

	emitRouteTemplates := func(c *ast.CallExpr, templates []goRouteTemplate, line int) {
		for _, tmpl := range templates {
			var methods []string
			if len(tmpl.methods) > 0 {
				methods = tmpl.methods
			} else if tmpl.methodIdx >= 0 && tmpl.methodIdx < len(c.Args) {
				if m := values.method(c.Args[tmpl.methodIdx]); m != "" {
					methods = []string{m}
				}
			}
			argVal := ""
			if tmpl.pathIdx >= 0 {
				if tmpl.pathIdx >= len(c.Args) {
					continue
				}
				argVal = values.routePath(c.Args[tmpl.pathIdx])
				if argVal == "" {
					continue
				}
			}
			full := tmpl.prefix + argVal + tmpl.suffix
			if tmpl.hasSpace {
				m, route, ok := strings.Cut(full, " ")
				if ok && isHTTPMethod(m) {
					sig.addRoute(m, muxRoute(route), path, line)
				}
				continue
			}
			for _, m := range methods {
				sig.addRoute(m, muxRoute(full), path, line)
			}
		}
	}

	emitRequestHelper := func(c *ast.CallExpr, helper goRequestHelper, line int) {
		method := helper.method
		if method == "" && helper.methodIdx >= 0 {
			if helper.methodIdx >= len(c.Args) {
				return
			}
			method = values.method(c.Args[helper.methodIdx])
		}
		if method == "" {
			return
		}
		if helper.pathIdx < 0 {
			for _, addr := range helper.fixedPaths {
				raw, env := splitOrigin(addr)
				raw = normalizeGoCallAddress(raw, env)
				sig.addCall(method, raw, env, fmt.Sprintf("%s:%d", path, line))
			}
			return
		}
		if helper.pathIdx >= len(c.Args) {
			return
		}
		argVals, ok := values.paths(c.Args[helper.pathIdx], 0)
		if !ok {
			return
		}
		for _, argVal := range argVals {
			full := helper.pathPrefix + argVal + helper.pathSuffix
			if len(helper.bases) > 0 {
				// Reject bare dynamic parameters passed to a base-prefixed helper.
				if !strings.HasPrefix(full, "/") {
					continue
				}
				for _, base := range helper.bases {
					var address string
					var addrOK bool
					if helper.replaceURL {
						address, addrOK = goReplaceURLPath(base, full)
					} else if helper.joinMode {
						address, addrOK = goJoinURL(base, full)
					} else {
						cleanPath := stripQueryAndFragment(full)
						if strings.HasPrefix(cleanPath, "/") && !strings.Contains(cleanPath, "..") {
							address, addrOK = strings.TrimSuffix(base, "/")+cleanPath, true
						}
					}
					if addrOK {
						raw, env := splitOrigin(address)
						raw = normalizeGoCallAddress(raw, env)
						sig.addCall(method, raw, env, fmt.Sprintf("%s:%d", path, line))
					}
				}
			} else {
				raw, env := splitOrigin(full)
				raw = normalizeGoCallAddress(raw, env)
				if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") || env != "" {
					sig.addCall(method, raw, env, fmt.Sprintf("%s:%d", path, line))
				}
			}
		}
	}

	var handleCall func(c *ast.CallExpr, line int) bool
	handleCall = func(c *ast.CallExpr, line int) bool {
		if helper, ok := lookupRequestHelper(c); ok {
			emitRequestHelper(c, helper, line)
			return true
		}
		if templates := lookupRouteHelper(c); len(templates) > 0 {
			emitRouteTemplates(c, templates, line)
			return true
		}
		if methods, routeExpr, handler, ok := values.muxMethodsCall(c); ok {
			route := values.routePath(routeExpr)
			for _, method := range methods {
				sig.addRoute(method, muxRoute(route), path, line)
			}
			if len(methods) == 1 && handler != nil {
				sig.responses.register(path, line, handler, imports)
			}
			return true
		}
		name := goCallName(c)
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
			raw := values.routePath(c.Args[0])
			sel, ok := goUnwrapFun(c.Fun).(*ast.SelectorExpr)
			if hasGin && ok && name == method && len(c.Args) >= 2 {
				if base, gin := values.ginBase(sel.X, 0); gin {
					if route := values.ginPath(base, c.Args[0]); route != "" {
						sig.addRoute(method, route, path, line)
						if len(c.Args) == 2 {
							sig.responses.registerGin(fset, path, line, c.Args[1], imports)
						}
					}
					return true
				}
			}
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
			if addrs, ok := values.paths(address, 0); ok {
				for _, value := range addrs {
					raw, env := splitOrigin(value)
					raw = normalizeGoCallAddress(raw, env)
					sig.addCall(method, raw, env, fmt.Sprintf("%s:%d", path, line))
				}
			}
		}
		return true
	}

	var blockStack []*ast.BlockStmt
	var nodeStack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			if len(nodeStack) > 0 {
				top := nodeStack[len(nodeStack)-1]
				nodeStack = nodeStack[:len(nodeStack)-1]
				if _, isBlk := top.(*ast.BlockStmt); isBlk && len(blockStack) > 0 {
					blockStack = blockStack[:len(blockStack)-1]
					if len(blockStack) > 0 {
						values.curBlock = blockStack[len(blockStack)-1]
					} else {
						values.curBlock = nil
					}
				}
			}
			return false
		}
		if blk, ok := n.(*ast.BlockStmt); ok {
			nodeStack = append(nodeStack, n)
			blockStack = append(blockStack, blk)
			values.curBlock = blk
			return true
		}
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) == 0 {
			nodeStack = append(nodeStack, n)
			return true
		}
		line := fset.PositionFor(c.Pos(), false).Line
		if loopObj := values.loopCalls[c]; loopObj != nil && !values.mutated[loopObj] {
			items := values.loopVars[loopObj]
			if len(items) > 0 {
				values.subst = map[*ast.Object]string{loopObj: ""}
				for _, item := range items {
					values.subst[loopObj] = item
					handleCall(c, line)
				}
				values.subst = nil
				nodeStack = append(nodeStack, n)
				return true
			}
		}
		cont := handleCall(c, line)
		if cont {
			nodeStack = append(nodeStack, n)
		}
		return cont
	})
	if len(sig.calls) > firstCall && !isGeneratedGoFile(path, s.content) {
		sig.goSDKRequests(path, fset, file, sig.calls[firstCall:])
	}
	return content
}

func stripQueryAndFragment(s string) string {
	s, _, _ = strings.Cut(s, "?")
	s, _, _ = strings.Cut(s, "#")
	return s
}

func normalizeGoCallAddress(raw, env string) string {
	if raw == "" {
		if env != "" {
			return "/"
		}
		return ""
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		stripped := stripQueryAndFragment(raw)
		if u, err := url.Parse(stripped); err == nil && u.User == nil && u.Hostname() != "" && u.Path == "" {
			return u.Scheme + "://" + u.Host + "/"
		}
	}
	return raw
}
