package discovery

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

// HandlerSpan is a physical, inclusive line range in a repository file.
// For Go, Name is a package function, Receiver.Method, or "inline" for a literal.
type HandlerSpan struct {
	File  string `json:"file"`
	Name  string `json:"name"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

type goSpanSymbol struct{ pkg, name string }
type goSpanRef struct {
	httpTarget  string
	symbol      goSpanSymbol
	constructor string
	factory     bool
	wrapped     string
	arity       int
	fallback    *goSpanRef
	wrapperFunc string
	argRefs     map[int]goSpanRef
}

type goSpanDecl struct {
	httpHandler    bool
	httpMiddleware bool
	span           HandlerSpan
	firstResult    string
	factory        bool
	request        string
	forwards       string
	arity          int
}

// GoRouteSpans resolves existing registration locations without loading Go
// packages. Only registration files and their direct package siblings are
// eligible. Missing evidence is omitted, including conditional definitions.
// Cap source at 1 MiB per file, 512 files per directory and 32 MiB per scan.
func GoRouteSpans(tree fs.FS, locations []string) map[string]HandlerSpan {
	return goRouteSpans(tree, locations, nil, nil)
}

func goRouteSpans(tree fs.FS, locations []string, checks map[HandlerSpan][]GoErrorBranch, writes map[HandlerSpan][]HTTPStatusWrite) map[string]HandlerSpan {
	requests := map[string]map[string]map[int]string{}
	for _, loc := range locations {
		i := strings.LastIndexByte(loc, ':')
		if i <= 0 {
			continue
		}
		file := loc[:i]
		line, err := strconv.Atoi(loc[i+1:])
		if err != nil || line < 1 || strconv.Itoa(line) != loc[i+1:] || !fs.ValidPath(file) ||
			strings.ContainsAny(file, "\\:\x00") || !goSpanFile(path.Base(file)) {
			continue
		}
		dir := path.Dir(file)
		if requests[dir] == nil {
			requests[dir] = map[string]map[int]string{}
		}
		if requests[dir][file] == nil {
			requests[dir][file] = map[int]string{}
		}
		requests[dir][file][line] = loc
	}

	out := map[string]HandlerSpan{}
	remaining := 32 << 20
	for _, dir := range sortedKeys(requests) {
		if remaining <= 0 {
			break
		}
		goSpanDirectory(tree, dir, requests[dir], out, &remaining, checks, writes)
	}
	return out
}

func goSpanFile(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && !strings.HasSuffix(name, ".pb.go") &&
		name[0] != '.' && name[0] != '_'
}

func conditionalGoFile(file *ast.File, name string, header []byte) bool {
	return ast.IsGenerated(file) || goPlatformFile.MatchString(name) ||
		bytes.Contains(header, []byte("//go:build")) || bytes.Contains(header, []byte("// +build"))
}

func goSpanDirectory(tree fs.FS, dir string, requested map[string]map[int]string, out map[string]HandlerSpan, remaining *int, checks map[HandlerSpan][]GoErrorBranch, writes map[HandlerSpan][]HTTPStatusWrite) {
	// Do not follow links supplied in a registration path.
	var parent string
	for part := range strings.SplitSeq(dir, "/") {
		parent = path.Join(parent, part)
		if info, err := fs.Lstat(tree, parent); err != nil || !info.IsDir() {
			return
		}
	}
	entries, err := fs.ReadDir(tree, dir)
	if err != nil {
		return
	}
	var registrations, siblings []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !goSpanFile(entry.Name()) {
			continue
		}
		file := path.Join(dir, entry.Name())
		if requested[file] != nil {
			registrations = append(registrations, file)
		} else {
			siblings = append(siblings, file)
		}
	}
	if len(registrations) == 0 || len(registrations)+len(siblings) > 512 {
		return
	}
	decls := map[goSpanSymbol]goSpanDecl{}
	wrappers := map[goSpanSymbol]int{}
	refs := map[string]goSpanRef{}
	var statuses *statusDirectory
	if writes != nil {
		statuses = &statusDirectory{sites: map[HandlerSpan][]statusSite{}, helpers: map[HandlerSpan]statusWriter{}}
	}
	for _, name := range append(registrations, siblings...) {
		lines := requested[name]
		if lines == nil && len(refs) == 0 && (statuses == nil || len(statuses.sites) == 0) {
			break // Inline handlers need no cross-file lookup.
		}
		src, ok := readCandidate(tree, name, int64(min(*remaining, 1<<20)))
		*remaining -= len(src)
		if !ok || *remaining < 0 {
			return
		}
		if lines == nil && !bytes.Contains(src, []byte("func")) {
			continue
		}
		set := token.NewFileSet()
		mode := parser.ParseComments
		if lines == nil && ((checks == nil && writes == nil) || !bytes.Contains(src, []byte("ResponseWriter"))) {
			mode |= parser.SkipObjectResolution
		}
		file, err := parser.ParseFile(set, name, src, mode)
		if err != nil {
			return // An unreadable sibling could hide a duplicate.
		}
		imports := map[string]string{}
		for _, spec := range file.Imports {
			pkg := goLiteral(spec.Path)
			alias := path.Base(pkg)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			imports[alias] = pkg
		}
		header := src[:set.PositionFor(file.Package, false).Offset]
		conditional := conditionalGoFile(file, name, header)
		var status *statusFile
		if statuses != nil && !conditional && imports["."] == "" && mode&parser.SkipObjectResolution == 0 {
			status = &statusFile{set: set, imports: imports, pkg: file.Name.Name, dir: statuses}
		}
		hasDBOS := hasImportPrefix(imports, "github.com/dbos-inc/dbos-transact-golang")
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			symbol := fn.Name.Name
			if fn.Recv != nil {
				if len(fn.Recv.List) != 1 || localTypeName(fn.Recv.List[0].Type) == "" {
					continue
				}
				symbol = localTypeName(fn.Recv.List[0].Type) + "." + symbol
			}
			key := goSpanSymbol{file.Name.Name, symbol}
			if _, duplicate := decls[key]; duplicate || conditional || fn.Body == nil {
				decls[key] = goSpanDecl{}
				continue
			}
			if hasDBOS && fn.Recv == nil {
				if fnIdx := dbosWrapperFnParamIdx(fn, imports); fnIdx >= 0 {
					wrappers[key] = fnIdx
				}
			}
			decl := goSpanDecl{span: goFunctionSpan(set, fn, name, symbol), factory: goHandlerFactory(fn, imports)}
			if fn.Type.TypeParams == nil && imports["."] == "" {
				decl.httpHandler = httpHandlerSignature(fn.Type, imports)
				decl.httpMiddleware = forwardsHTTP(fn, imports)
			}
			if fn.Recv == nil && fn.Type.Results.NumFields() > 0 {
				decl.firstResult = localTypeName(fn.Type.Results.List[0].Type)
				if fn.Type.TypeParams == nil && imports["."] == "" {
					decl.request = goSpanRequest(fn.Type, imports)
					decl.forwards = goSpanForwarding(fn, imports)
					decl.arity = fn.Type.Params.NumFields()
				}
			}
			if checks != nil && imports["."] == "" && mode&parser.SkipObjectResolution == 0 {
				if branches, ok := goErrorBranches(set, fn, decl.factory, imports); ok {
					checks[decl.span] = branches
				}
			}
			if status != nil {
				if helper := status.forwarding(fn); helper.line != 0 {
					statuses.helpers[decl.span] = helper
				}
				body, typ := httpHandlerBody(fn, decl.factory)
				status.inspect(decl.span, typ, body)
			}
			decls[key] = decl
		}
		if lines != nil && !conditional && imports["."] == "" {
			goSpanRegistrations(set, file, name, lines, imports, refs, out, status)
		}
	}
	if statuses != nil {
		statuses.resolve(decls, writes)
	}
	resolveRef := func(ref goSpanRef) (HandlerSpan, bool) {
		if ref.symbol.name == "" {
			return HandlerSpan{}, false
		}
		if ref.constructor != "" {
			// Resolve the declared return type, never the constructor name.
			typ := decls[goSpanSymbol{ref.symbol.pkg, ref.constructor}].firstResult
			if typ == "" {
				return HandlerSpan{}, false
			}
			ref.symbol.name = typ + "." + ref.symbol.name
		}
		decl := decls[ref.symbol]
		if ref.httpTarget != "" {
			if decl.httpMiddleware {
				target := decls[goSpanSymbol{ref.symbol.pkg, ref.httpTarget}]
				return target.span, target.httpHandler
			}
			// Only bare function calls are also candidates for the
			// existing factory and single-request forwarding checks.
			if !ref.factory {
				return HandlerSpan{}, false
			}
		}
		if ref.wrapped != "" && decl.forwards != "" && ref.arity == decl.arity {
			target := decls[goSpanSymbol{ref.symbol.pkg, ref.wrapped}]
			if target.request == decl.forwards && target.span.File != "" {
				return target.span, true
			}
			return HandlerSpan{}, false
		}
		if decl.span.File != "" && decl.factory == ref.factory {
			return decl.span, true
		}
		return HandlerSpan{}, false
	}
	for loc, ref := range refs {
		if ref.wrapperFunc != "" {
			if fnIdx, ok := wrappers[goSpanSymbol{ref.symbol.pkg, ref.wrapperFunc}]; ok {
				if argRef, exists := ref.argRefs[fnIdx]; exists {
					if span, ok := resolveRef(argRef); ok {
						out[loc] = span
					}
				}
				continue
			}
		}
		if span, ok := resolveRef(ref); ok {
			out[loc] = span
		} else if ref.fallback != nil {
			if span, ok := resolveRef(*ref.fallback); ok {
				out[loc] = span
			}
		}
	}
}

func goFunctionSpan(set *token.FileSet, fn ast.Node, file, name string) HandlerSpan {
	return HandlerSpan{File: file, Name: name, Start: set.PositionFor(fn.Pos(), false).Line, End: set.PositionFor(fn.End(), false).Line}
}

// A handler-producing function owns its returned closure. A middleware
// taking another handler needs separate evidence of forwarding.
func goHandlerFactory(fn *ast.FuncDecl, imports map[string]string) bool {
	handler := func(t ast.Expr) bool {
		return fromPackage(t, imports, "net/http", "Handler") || fromPackage(t, imports, "net/http", "HandlerFunc")
	}
	if fn.Type.Results.NumFields() != 1 || !handler(fn.Type.Results.List[0].Type) {
		return false
	}
	return !slices.ContainsFunc(fn.Type.Params.List, func(p *ast.Field) bool {
		t := p.Type
		for {
			switch param := ast.Unparen(t).(type) {
			case *ast.Ellipsis:
				t = param.Elt
			case *ast.ArrayType:
				t = param.Elt
			case *ast.FuncType:
				return param.Params.NumFields() == 2 && fromPackage(param.Params.List[0].Type, imports, "net/http", "ResponseWriter")
			default:
				return handler(param)
			}
		}
	})
}

// The HTTP analyzer also records calls to a local function that supplies
// a verb and takes a path parameter. Trace it only when its entire body is
// one registration, with no competing handler inside that registration.
func goSpanHelpers(file *ast.File, name string, imports map[string]string) map[*ast.Object]ast.Expr {
	helpers := map[*ast.Object]ast.Expr{}
	regs := collectGoValues(file, nil, name, imports).registrations(file)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || fn.Name.Obj == nil || len(regs[fn.Name.Name]) == 0 {
			continue
		}
		obj := fn.Name.Obj
		// An unresolved helper still competes with other registrations on its line.
		helpers[obj] = nil
		if len(fn.Body.List) != 1 {
			continue
		}
		stmt, ok := fn.Body.List[0].(*ast.ExprStmt)
		if !ok {
			continue
		}
		call, ok := stmt.X.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 || (goCallName(call) != "HandleFunc" && goCallName(call) != "Handle") {
			continue
		}
		helpers[obj] = call.Args[1]
		for n := range ast.Preorder(call.Args[1]) {
			if c, ok := n.(*ast.CallExpr); ok && (goCallName(c) == "HandleFunc" || goCallName(c) == "Handle") {
				helpers[obj] = nil
				break
			}
		}
	}
	return helpers
}

func goSpanRegistrations(set *token.FileSet, file *ast.File, name string, lines map[int]string, imports map[string]string, refs map[string]goSpanRef, out map[string]HandlerSpan, status *statusFile) {
	type spanCandidate struct {
		primary     ast.Expr
		fallback    ast.Expr
		wrapperFunc string
		argExprs    []ast.Expr
	}
	handlers := map[string]*spanCandidate{}
	types := map[*ast.Object]string{}
	var helpers map[*ast.Object]ast.Expr
	record := func(loc string, h ast.Expr) {
		if _, seen := handlers[loc]; seen {
			handlers[loc] = nil
			return
		}
		if h == nil {
			handlers[loc] = nil
			return
		}
		handlers[loc] = &spanCandidate{primary: h}
	}
	recordWorkflow := func(loc string, cand *spanCandidate) {
		if _, seen := handlers[loc]; seen {
			handlers[loc] = nil
			return
		}
		handlers[loc] = cand
	}
	for node := range ast.Preorder(file) {
		switch n := node.(type) {
		case *ast.CompositeLit:
			handlerFieldTypes(n, types)
		case *ast.CallExpr:
			loc := lines[set.PositionFor(n.Pos(), false).Line]
			if loc == "" {
				continue
			}
			if id, ok := n.Fun.(*ast.Ident); ok && id.Obj != nil && id.Obj.Kind == ast.Fun {
				if helpers == nil {
					helpers = goSpanHelpers(file, name, imports)
				}
				if h, known := helpers[id.Obj]; known {
					record(loc, h)
					continue
				}
			}
			if primary, fallback, wrapperFunc, argExprs, isWF := goWorkflowRegHandler(n, imports); isWF {
				recordWorkflow(loc, &spanCandidate{
					primary:     primary,
					fallback:    fallback,
					wrapperFunc: wrapperFunc,
					argExprs:    argExprs,
				})
				continue
			}
			method := goCallName(n)
			if len(n.Args) < 2 {
				continue
			}
			if method != "Handle" && method != "HandleFunc" {
				if !ast.IsExported(method) || !isHTTPMethod(strings.ToUpper(method)) || fromPackage(n.Fun, imports, "net/http", method) {
					continue
				}
			}
			if len(n.Args) != 2 {
				record(loc, nil)
			} else {
				record(loc, n.Args[1])
			}
		}
	}
	pkgName := file.Name.Name
	for loc, cand := range handlers {
		if cand == nil || cand.primary == nil {
			continue
		}
		if lit, ok := goInlineHandlerLit(cand.primary, imports); ok {
			out[loc] = goFunctionSpan(set, lit, name, "inline")
			if status != nil {
				status.inspect(out[loc], lit.Type, lit.Body)
			}
			continue
		}
		ref, hasPrimary := goSpanExprRef(cand.primary, pkgName, imports, types)
		if cand.fallback != nil {
			if lit, ok := goInlineHandlerLit(cand.fallback, imports); ok && !hasPrimary {
				out[loc] = goFunctionSpan(set, lit, name, "inline")
				continue
			}
			if fb, ok := goSpanExprRef(cand.fallback, pkgName, imports, types); ok {
				if !hasPrimary {
					ref = fb
					hasPrimary = true
				} else {
					ref.fallback = &fb
				}
			}
		}
		if cand.wrapperFunc != "" {
			argRefs := map[int]goSpanRef{}
			for i, arg := range cand.argExprs {
				if ar, ok := goSpanExprRef(arg, pkgName, imports, types); ok {
					argRefs[i] = ar
				}
			}
			if len(argRefs) > 0 {
				if !hasPrimary {
					ref.symbol.pkg = pkgName
				}
				ref.wrapperFunc = cand.wrapperFunc
				ref.argRefs = argRefs
				hasPrimary = true
			}
		}
		if hasPrimary {
			refs[loc] = ref
		}
	}
}

func goInlineHandlerLit(handler ast.Expr, imports map[string]string) (*ast.FuncLit, bool) {
	h := unwrapHTTPHandlerFunc(handler, imports)
	lit, ok := h.(*ast.FuncLit)
	return lit, ok
}

func unwrapHTTPHandlerFunc(handler ast.Expr, imports map[string]string) ast.Expr {
	h := ast.Unparen(handler)
	if call, ok := h.(*ast.CallExpr); ok && len(call.Args) == 1 {
		if inner, ok := call.Args[0].(*ast.CallExpr); ok && fromPackage(inner.Fun, imports, "net/http", "HandlerFunc") {
			call = inner
		}
		if len(call.Args) == 1 && fromPackage(call.Fun, imports, "net/http", "HandlerFunc") {
			h = ast.Unparen(call.Args[0])
		}
	}
	return h
}

func goSpanExprRef(handler ast.Expr, pkgName string, imports map[string]string, types map[*ast.Object]string) (goSpanRef, bool) {
	h := goUnwrapFun(unwrapHTTPHandlerFunc(handler, imports))
	if call, ok := h.(*ast.CallExpr); ok {
		wrapper, target := httpMiddlewareSymbols(call, imports, types)
		if id, ok := call.Fun.(*ast.Ident); ok && localFunction(id) {
			return goSpanRef{
				httpTarget: target,
				symbol:     goSpanSymbol{pkgName, id.Name},
				factory:    true,
				wrapped:    goSpanWrapped(call),
				arity:      len(call.Args),
			}, true
		}
		if wrapper != "" && target != "" {
			return goSpanRef{symbol: goSpanSymbol{pkgName, wrapper}, httpTarget: target}, true
		}
		return goSpanRef{}, false
	}
	if symbol := goHandlerSymbol(h, imports, types); symbol != "" {
		return goSpanRef{symbol: goSpanSymbol{pkgName, symbol}}, true
	}
	if sel, ok := h.(*ast.SelectorExpr); ok {
		if id, ok := sel.X.(*ast.Ident); ok && id.Obj != nil {
			if _, constructor := localReceiver(id.Obj); constructor != "" {
				return goSpanRef{symbol: goSpanSymbol{pkgName, sel.Sel.Name}, constructor: constructor}, true
			}
		}
		// Method expressions: (*Receiver).Method or Receiver.Method for a same-package type.
		base := ast.Unparen(sel.X)
		if star, ok := base.(*ast.StarExpr); ok {
			if id, ok := ast.Unparen(star.X).(*ast.Ident); ok && (id.Obj == nil || id.Obj.Kind == ast.Typ) && imports[id.Name] == "" {
				return goSpanRef{symbol: goSpanSymbol{pkgName, id.Name + "." + sel.Sel.Name}}, true
			}
		} else if id, ok := base.(*ast.Ident); ok && (id.Obj == nil || id.Obj.Kind == ast.Typ) && imports[id.Name] == "" {
			return goSpanRef{symbol: goSpanSymbol{pkgName, id.Name + "." + sel.Sel.Name}}, true
		}
	}
	return goSpanRef{}, false
}

func hasImportPrefix(imports map[string]string, prefix string) bool {
	for _, pkg := range imports {
		if strings.HasPrefix(pkg, prefix) {
			return true
		}
	}
	return false
}

func isDirectDBOSRegCall(call *ast.CallExpr, imports map[string]string) bool {
	sel, ok := goUnwrapFun(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "RegisterWorkflow" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Obj != nil {
		return false
	}
	return strings.HasPrefix(imports[id.Name], "github.com/dbos-inc/dbos-transact-golang")
}

func dbosWrapperFnParamIdx(fn *ast.FuncDecl, imports map[string]string) int {
	if fn == nil || fn.Body == nil || fn.Recv != nil {
		return -1
	}
	paramIdx := goFuncParamIndices(fn)
	if len(paramIdx) == 0 {
		return -1
	}
	fnIdx := -1
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if fnIdx >= 0 {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || !isDirectDBOSRegCall(call, imports) || len(call.Args) < 2 {
			return true
		}
		if id, ok := ast.Unparen(call.Args[1]).(*ast.Ident); ok {
			if pi, isParam := paramIdx[id.Name]; isParam {
				fnIdx = pi
				return false
			}
		}
		return true
	})
	return fnIdx
}

func goWorkflowRegHandler(call *ast.CallExpr, imports map[string]string) (primary, fallback ast.Expr, wrapperFunc string, argExprs []ast.Expr, ok bool) {
	method := goCallName(call)
	switch method {
	case "RegisterWorkflow":
		if isDirectDBOSRegCall(call, imports) {
			if len(call.Args) >= 2 {
				return call.Args[1], nil, "", nil, true
			}
			return nil, nil, "", nil, false
		}
		if len(call.Args) == 1 {
			if hasImportPrefix(imports, "go.temporal.io/sdk") || hasImportPrefix(imports, "github.com/dbos-inc/dbos-transact-golang") {
				return call.Args[0], nil, "", nil, true
			}
			return nil, nil, "", nil, false
		}
		if len(call.Args) >= 2 {
			if id, isIdent := goUnwrapFun(call.Fun).(*ast.Ident); isIdent && localFunction(id) {
				wrapperFunc = id.Name
				argExprs = call.Args
			}
			if len(call.Args) == 2 {
				return call.Args[1], nil, wrapperFunc, argExprs, true
			}
			// For 3+ args on a wrapper: `RegisterWorkflow(ctx, name, fn, ...)` passes
			// the handler at arg[2], whereas `RegisterWorkflow(ctx, fn, WithOpt(...))`
			// passes an option call at arg[2] and the handler at arg[1].
			if _, isOptCall := ast.Unparen(call.Args[2]).(*ast.CallExpr); isOptCall {
				return call.Args[1], call.Args[2], wrapperFunc, argExprs, true
			}
			return call.Args[2], call.Args[1], wrapperFunc, argExprs, true
		}
	case "RegisterWorkflowWithOptions", "RegisterActivity", "RegisterActivityWithOptions":
		if len(call.Args) >= 1 && hasImportPrefix(imports, "go.temporal.io/sdk") {
			return call.Args[0], nil, "", nil, true
		}
	}
	return nil, nil, "", nil, false
}
