package discovery

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

// GoRouteHandlers maps existing Go Handle and HandleFunc locations to local
// function names or Receiver.Method symbols. Consumers must match the symbol
// in the same package directory. For middleware candidates, GoRouteSpans
// also checks package siblings for a unique forwarding implementation.
func GoRouteHandlers(tree fs.FS, locations []string) map[string]string {
	files := map[string]map[int]string{}
	for _, location := range locations {
		colon := strings.LastIndexByte(location, ':')
		if colon <= 0 {
			continue
		}
		name := location[:colon]
		line, err := strconv.Atoi(location[colon+1:])
		if err != nil || line <= 0 || strconv.Itoa(line) != location[colon+1:] || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") ||
			!strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if files[name] == nil {
			files[name] = map[int]string{}
		}
		files[name][line] = location
	}
	out := map[string]string{}
	var wrapped []string
	for name, lines := range files {
		src, ok := readCandidate(tree, name, 1<<20)
		if !ok {
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, name, src, 0)
		if err != nil {
			continue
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
		handlers := map[string]ast.Expr{}
		types := map[*ast.Object]string{}
		for n := range ast.Preorder(file) {
			switch x := n.(type) {
			case *ast.CompositeLit:
				handlerFieldTypes(x, types)
			case *ast.CallExpr:
				if len(x.Args) != 2 || (goCallName(x) != "Handle" && goCallName(x) != "HandleFunc") {
					break
				}
				key := lines[set.PositionFor(x.Pos(), false).Line]
				if _, seen := handlers[key]; seen {
					handlers[key] = nil // multiple registrations on one line
				} else if key != "" {
					handlers[key] = x.Args[1]
				}
			}
		}
		for key, handler := range handlers {
			if symbol := goHandlerSymbol(handler, imports, types); symbol != "" {
				out[key] = symbol
			} else if call, ok := handler.(*ast.CallExpr); ok {
				if wrapper, target := httpMiddlewareSymbols(call, imports, types); wrapper != "" && target != "" {
					wrapped = append(wrapped, key)
				}
			}
		}
	}
	for loc, span := range GoRouteSpans(tree, wrapped) {
		out[loc] = span.Name
	}
	return out
}

// A constructor may be declared elsewhere. A value stored in a local
// struct's *T field proves the receiver without guessing from NewT's name.
func handlerFieldTypes(lit *ast.CompositeLit, types map[*ast.Object]string) {
	id, ok := lit.Type.(*ast.Ident)
	if !ok || id.Obj == nil {
		return
	}
	spec, ok := id.Obj.Decl.(*ast.TypeSpec)
	if !ok {
		return
	}
	st, ok := spec.Type.(*ast.StructType)
	if !ok {
		return
	}
	fields := map[string]string{}
	for _, f := range st.Fields.List {
		if _, ptr := f.Type.(*ast.StarExpr); ptr {
			for _, field := range f.Names {
				fields[field.Name] = localTypeName(f.Type)
			}
		}
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, _ := kv.Key.(*ast.Ident)
		value, _ := kv.Value.(*ast.Ident)
		if key != nil && value != nil && value.Obj != nil && fields[key.Name] != "" {
			typ := fields[key.Name]
			if old, exists := types[value.Obj]; exists && old != typ {
				typ = ""
			}
			types[value.Obj] = typ
		}
	}
}

func goHandlerSymbol(handler ast.Expr, imports map[string]string, types map[*ast.Object]string) string {
	if call, ok := handler.(*ast.CallExpr); ok {
		// Follow middleware only to an explicit http.HandlerFunc conversion.
		if len(call.Args) == 1 {
			if inner, ok := call.Args[0].(*ast.CallExpr); ok && fromPackage(inner.Fun, imports, "net/http", "HandlerFunc") {
				call = inner
			}
		}
		if len(call.Args) == 1 && fromPackage(call.Fun, imports, "net/http", "HandlerFunc") {
			handler = call.Args[0]
		} else {
			// A factory may decode inside its returned closure. Reject
			// middleware accepting another handler as a parameter.
			id, ok := call.Fun.(*ast.Ident)
			if !ok || id.Obj == nil {
				return ""
			}
			isHandler := func(f *ast.Field) bool {
				return fromPackage(f.Type, imports, "net/http", "HandlerFunc") || fromPackage(f.Type, imports, "net/http", "Handler")
			}
			fn, ok := id.Obj.Decl.(*ast.FuncDecl)
			if ok && fn.Type.Results.NumFields() == 1 && isHandler(fn.Type.Results.List[0]) && !slices.ContainsFunc(fn.Type.Params.List, isHandler) {
				return id.Name
			}
			return ""
		}
	}
	switch h := handler.(type) {
	case *ast.Ident:
		if localFunction(h) {
			return h.Name
		}
	case *ast.SelectorExpr:
		if id, ok := h.X.(*ast.Ident); ok && id.Obj != nil {
			receiver, _ := localReceiver(id.Obj)
			if receiver == "" {
				receiver = types[id.Obj]
			}
			if receiver != "" {
				return receiver + "." + h.Sel.Name
			}
		}
	}
	return ""
}
