package discovery

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/gosource"
)

// Record compact facts while walking the same Go syntax trees as the route
// scanner. No packages are built, loaded from the network or executed.
type goResponses struct {
	aliases       map[string]string
	incomplete    map[string]bool
	modules       gosource.Modules
	models        map[string]*responseStruct
	returns       map[responseMethod]responseRef
	registrations map[string]responseHandler
	functions     map[string]*responseFunc
	structs       map[string]map[string]responseField
	custom        map[string]bool
	results       map[string]responseType
}

type responseHandler struct {
	inline                  *responseFunc
	gin                     bool
	name, receiver, factory string
	method                  bool
}

type writerCall struct {
	direct         bool
	name, location string
	args           []responseValue
}

type responseField struct {
	name                     string
	optional, slice, dynamic bool
}

type responseFunc struct {
	gin                       bool
	typed                     *structPayload
	literal                   *responseMap
	statusParam, payloadParam int
	location                  string
	receiver                  string
	helpers                   []writerCall
	// Preserve the separate literal-field check against declared schemas.
	typ, importPath string
	fields          map[string]responseValue
}

type responseEnvelope struct {
	literal               *responseMap
	location, caller, typ string
	fields                map[string]responseField
}

func (g *goResponses) module(file, content string) {
	dir := path.Dir(file)
	if g.modules == nil {
		g.modules = gosource.Modules{}
	}
	g.modules[dir] = gosource.ModuleAt(dir, content)
}

func (g *goResponses) register(file string, line int, handler ast.Expr, imports map[string]string) {
	g.bind(file, line, responseHandlerRef(file, handler, imports))
}

func (g *goResponses) registerGin(fs *token.FileSet, file string, line int, handler ast.Expr, imports map[string]string) {
	ref := responseHandler{gin: true}
	switch h := handler.(type) {
	case *ast.FuncLit:
		ref.inline = inspectGinResponse(fs, &ast.FuncDecl{Type: h.Type, Body: h.Body}, imports)
	case *ast.Ident, *ast.SelectorExpr:
		ref = responseHandlerRef(file, handler, imports)
		// A method name alone cannot identify the receiver.
		if ref.method && ref.receiver == "" && ref.factory == "" {
			ref.name = ""
		}
		ref.gin = true
	}
	g.bind(file, line, ref)
}

func responseHandlerRef(file string, handler ast.Expr, imports map[string]string) responseHandler {
	// A handler is often wrapped by middleware or http.HandlerFunc.
	for {
		call, ok := handler.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			break
		}
		handler = call.Args[0]
	}
	var ref responseHandler
	switch h := handler.(type) {
	case *ast.Ident:
		if localFunction(h) {
			ref.name = path.Join(path.Dir(file), h.Name)
		}
	case *ast.SelectorExpr:
		// A handler in another package cannot be a method declared here.
		if id, ok := h.X.(*ast.Ident); ok && (id.Obj != nil || imports[id.Name] == "") {
			ref.method = true
			if id.Obj != nil {
				ref.receiver, ref.factory = localReceiver(id.Obj)
			}
			if id.Obj == nil || ref.receiver != "" || ref.factory != "" {
				ref.name = path.Join(path.Dir(file), h.Sel.Name)
			}
		}
	}
	return ref
}

func (g *goResponses) bind(file string, line int, ref responseHandler) {
	if g.registrations == nil {
		g.registrations = map[string]responseHandler{}
	}
	key := fmt.Sprintf("%s:%d", file, line)
	if _, exists := g.registrations[key]; exists {
		ref = responseHandler{}
	}
	g.registrations[key] = ref
}

func (g *goResponses) inspect(fset *token.FileSet, file *ast.File, filename string) map[string]string {
	imports := map[string]string{}
	for _, spec := range file.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(p)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = p
	}
	if g.structs == nil {
		g.structs = map[string]map[string]responseField{}
		g.custom = map[string]bool{}
		g.functions = map[string]*responseFunc{}
		g.results = map[string]responseType{}
		g.models = map[string]*responseStruct{}
		g.returns = map[responseMethod]responseRef{}
	}
	dir := path.Dir(filename)
	for _, d := range file.Decls {
		switch decl := d.(type) {
		case *ast.GenDecl:
			if decl.Tok != token.TYPE {
				continue
			}
			for _, spec := range decl.Specs {
				t, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				key := path.Join(dir, t.Name.Name)
				if t.Assign.IsValid() {
					if id, ok := ast.Unparen(t.Type).(*ast.Ident); ok {
						if g.aliases == nil {
							g.aliases = map[string]string{}
						}
						g.aliases[key] = path.Join(dir, id.Name)
					}
				}
				st, ok := t.Type.(*ast.StructType)
				if _, dup := g.models[key]; dup || !ok || t.TypeParams.NumFields() != 0 || t.Assign.IsValid() {
					g.models[key] = nil
				} else {
					g.models[key] = describeResponseStruct(fset, filename, imports, st)
				}
				if !ok {
					continue
				}
				if _, exists := g.structs[key]; exists {
					g.structs[key] = nil
					continue
				}
				g.structs[key] = responseFields(st)
			}
		case *ast.FuncDecl:
			g.indexResult(filename, imports, decl)
			key := path.Join(dir, decl.Name.Name)
			if decl.Recv == nil {
				var result responseType
				if _, dup := g.results[key]; !dup && decl.Type.Results.NumFields() > 0 {
					t := decl.Type.Results.List[0].Type
					result = responseType{name: localTypeName(t), slice: responseSlice(t)}
				}
				g.results[key] = result
			}
			if (decl.Name.Name == "MarshalJSON" || decl.Name.Name == "MarshalText" || decl.Name.Name == "MarshalJSONTo") && decl.Recv != nil && len(decl.Recv.List) == 1 {
				if name := localTypeName(decl.Recv.List[0].Type); name != "" {
					g.custom[path.Join(dir, name)] = true
				}
			}
			if decl.Body == nil || len(decl.Type.Params.List) == 0 {
				continue
			}
			first := decl.Type.Params.List[0]
			gin := ginContext(decl, imports) != nil
			if !gin && (len(first.Names) != 1 || !fromPackage(first.Type, imports, "net/http", "ResponseWriter")) {
				continue
			}
			if _, dup := g.functions[key]; dup {
				g.functions[key] = nil
				continue
			}
			if gin {
				g.functions[key] = inspectGinResponse(fset, decl, imports)
			} else {
				g.functions[key] = inspectResponse(fset, decl, first.Names[0].Obj, imports)
			}
		}
	}
	return imports
}

func responseFields(st *ast.StructType) map[string]responseField {
	fields := map[string]responseField{}
	tags := map[string]bool{}
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			// Embedded types can promote a custom marshaler.
			return nil
		}
		if len(f.Names) != 1 || !f.Names[0].IsExported() || f.Tag == nil {
			continue
		}
		tag, _ := strconv.Unquote(f.Tag.Value)
		name, opts, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		if tags[name] {
			return nil // ambiguous JSON tag
		}
		tags[name] = true
		options := strings.Split(opts, ",")
		fields[f.Names[0].Name] = responseField{
			name:     name,
			optional: slices.Contains(options, "omitempty") || slices.Contains(options, "omitzero"),
			slice:    responseSlice(f.Type),
			dynamic:  untypedPayload(f.Type),
		}
	}
	return fields
}

func fromPackage(x ast.Expr, imports map[string]string, pkg, name string) bool {
	ref, ok := x.(*ast.SelectorExpr)
	if !ok || ref.Sel.Name != name {
		return false
	}
	id, ok := ref.X.(*ast.Ident)
	return ok && id.Obj == nil && imports[id.Name] == pkg
}

func inspectResponse(fset *token.FileSet, fn *ast.FuncDecl, writer *ast.Object, imports map[string]string) *responseFunc {
	if writer == nil {
		return nil
	}
	result := &responseFunc{}
	if fn.Recv != nil {
		if len(fn.Recv.List) != 1 {
			return nil
		}
		result.receiver = localTypeName(fn.Recv.List[0].Type)
		if result.receiver == "" {
			return nil
		}
	}
	values := responseParams(fn)
	direct := map[ast.Stmt]bool{}
	topLevel := map[ast.Expr]bool{}
	for _, stmt := range fn.Body.List {
		direct[stmt] = true
		switch s := stmt.(type) {
		case *ast.ExprStmt:
			topLevel[s.X] = true
		case *ast.AssignStmt:
			if len(s.Rhs) == 1 {
				topLevel[s.Rhs[0]] = true
			}
		}
	}
	uses := map[*ast.Object]int{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Obj != nil {
			uses[id.Obj]++
		}
		return true
	})
	payload := func(x ast.Expr) (*responseMap, *structPayload) {
		x = responseInitializer(x, direct, uses)
		if literal := literalResponseMap(fset, x); literal != nil {
			return literal, nil
		}
		return nil, typedPayload(fset, fn, imports, x)
	}
	valid := true
	wroteHeader := false
	isWriter := func(x ast.Expr) bool { id, ok := x.(*ast.Ident); return ok && id.Obj == writer }
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if _, nested := node.(*ast.FuncLit); nested {
			return false
		}
		if stmt, ok := node.(*ast.AssignStmt); ok {
			for _, lhs := range stmt.Lhs {
				if isWriter(lhs) {
					valid = false
				}
			}
			values.assign(stmt, direct[stmt])
		}
		c, ok := node.(*ast.CallExpr)
		if !ok || len(c.Args) == 0 {
			return true
		}
		if helper, ok := c.Fun.(*ast.Ident); ok && isWriter(c.Args[0]) && localFunction(helper) {
			pos := fset.PositionFor(c.Pos(), false)
			call := writerCall{direct: topLevel[c], name: helper.Name, location: fmt.Sprintf("%s:%d", pos.Filename, pos.Line)}
			for _, arg := range c.Args {
				value := values.source(arg)
				if topLevel[c] {
					value.literal, value.typed = payload(arg)
				}
				value.okStatus = responseOK(arg, imports)
				call.args = append(call.args, value)
			}
			result.helpers = append(result.helpers, call)
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if sel.Sel.Name == "Write" && isWriter(sel.X) {
			// An additional raw body may bypass the JSON envelope.
			valid = false
		}
		if sel.Sel.Name == "WriteHeader" && isWriter(sel.X) {
			if wroteHeader || result.location != "" {
				valid = false
			}
			wroteHeader = true
			if status := values.source(c.Args[0]).statusParam; status > 0 {
				result.statusParam = status
			} else if !responseOK(c.Args[0], imports) {
				valid = false
			}
		}
		encoder, ok := sel.X.(*ast.CallExpr)
		if !ok || sel.Sel.Name != "Encode" || !fromPackage(encoder.Fun, imports, "encoding/json", "NewEncoder") || len(encoder.Args) != 1 || !isWriter(encoder.Args[0]) {
			return true
		}
		if result.location != "" {
			valid = false
			return false
		}
		pos := fset.PositionFor(c.Pos(), false)
		result.location = fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
		obj := c.Args[0]
		if addr, ok := obj.(*ast.UnaryExpr); ok && addr.Op == token.AND {
			obj = addr.X
		}
		if topLevel[c] {
			result.payloadParam = values.source(obj).parameter
			result.literal, result.typed = payload(obj)
		}
		lit, ok := obj.(*ast.CompositeLit)
		if !ok {
			return false
		}
		switch t := lit.Type.(type) {
		case *ast.Ident:
			// A local type declaration can shadow a package-level DTO.
			if t.Obj == nil || t.Obj.Pos() < fn.Pos() || t.Obj.Pos() > fn.End() {
				result.typ = t.Name
			}
		case *ast.SelectorExpr:
			if id, ok := t.X.(*ast.Ident); ok && id.Obj == nil && imports[id.Name] != "" {
				result.typ = t.Sel.Name
				result.importPath = imports[id.Name]
			}
		}
		result.fields = map[string]responseValue{}
		for _, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					result.fields[id.Name] = values.source(kv.Value)
				}
			}
		}
		return false
	})
	if !valid {
		return nil
	}
	return result
}

// Follow at most one same-package writer helper. Ambiguous method names,
// custom JSON encoding and multiple possible success envelopes are skipped.
func (g *goResponses) envelope(location string) responseEnvelope {
	ref := g.registrations[location]
	handler := g.functions[ref.name]
	if ref.inline != nil {
		handler = ref.inline
	}
	if handler == nil || handler.gin != ref.gin || (handler.receiver != "") != ref.method {
		return responseEnvelope{}
	}
	dir := path.Dir(ref.name)
	if ref.receiver != "" && ref.receiver != handler.receiver {
		return responseEnvelope{}
	}
	if ref.factory != "" && g.results[path.Join(dir, ref.factory)].name != handler.receiver {
		return responseEnvelope{}
	}
	literal := handler
	var call writerCall
	for _, helper := range handler.helpers {
		fn := g.functions[path.Join(dir, helper.name)]
		if fn == nil || fn.gin || fn.receiver != "" || fn.location == "" {
			continue
		}
		if literal.location != "" {
			return responseEnvelope{}
		}
		literal = fn
		call = helper
	}
	var keys *responseMap
	if literal == handler || call.direct {
		keys = g.mapAt(literal, call)
	}
	env := responseEnvelope{literal: keys, location: literal.location, caller: call.location}
	if literal.typ == "" || literal.statusParam != 0 {
		return env
	}
	key := g.named(responseRef{file: ref.name, imported: literal.importPath, name: literal.typ})
	if key == "" || g.custom[key] {
		return env
	}
	fields := map[string]responseField{}
	for field, value := range literal.fields {
		tag, ok := g.structs[key][field]
		if !ok {
			continue
		}
		if value.parameter > 0 && value.parameter <= len(call.args) {
			value = call.args[value.parameter-1]
		}
		if tag.dynamic {
			tag.slice = value.slice || value.result != "" && g.results[path.Join(dir, value.result)].slice
		}
		fields[tag.name] = tag
	}
	env.typ, env.fields = literal.typ, fields
	return env
}

// Look for fields documented under one parent yet serialized at the root.
// A single shared name is weak evidence unless Go also passes a slice where
// the contract describes a nested object.
func misplacedFields(env responseEnvelope, route documentedRoute) string {
	if len(env.fields) < 2 || !slices.Contains(route.op.StatusCodes, "200") {
		return ""
	}
	for _, code := range route.op.StatusCodes {
		// ResponseFields merges all successes and the default response.
		if code == "default" || code != "200" && strings.HasPrefix(code, "2") {
			return ""
		}
	}
	names := map[string]bool{}
	arrays := map[string]bool{}
	for _, field := range route.op.ResponseFields {
		names[field] = true
		if array, _, ok := strings.Cut(field, "[]."); ok {
			arrays[array] = true
		}
	}
	moved := map[string][]string{}
	for _, field := range route.op.ResponseFields {
		parent, leaf, ok := strings.Cut(field, ".")
		if !ok || !names[parent] || names[leaf] || strings.Contains(leaf, ".") {
			continue
		}
		// A union may also allow an array directly at the same path.
		if arrays[parent] || env.fields[parent].name == "" || env.fields[leaf].name == "" {
			continue
		}
		moved[parent] = append(moved[parent], leaf)
	}
	for _, parent := range sortedKeys(moved) {
		fields := moved[parent]
		if len(fields) < 2 && !env.fields[parent].slice {
			continue
		}
		return env.message(parent, fields, arrays)
	}
	return ""
}

func (env responseEnvelope) message(parent string, fields []string, arrays map[string]bool) string {
	var optional, documented []string
	for _, field := range fields {
		if env.fields[field].optional {
			optional = append(optional, field)
		}
		documented = append(documented, parent+"."+field)
	}

	msg := fmt.Sprintf("Go type %s declares %s at the top level", env.typ, strings.Join(fields, ", "))
	if len(optional) > 0 {
		msg += fmt.Sprintf(" (%s optional)", strings.Join(optional, ", "))
	}
	msg += "."
	if env.fields[parent].slice {
		origin := "The handler"
		if env.caller != "" {
			origin += " at " + env.caller
		}
		msg += fmt.Sprintf(" %s passes a slice for %q.", origin, parent)
		for _, list := range sortedKeys(arrays) {
			if name, ok := strings.CutPrefix(list, parent+"."); ok && !strings.Contains(name, ".") {
				documented = append(documented, list+"[]")
			}
		}
	} else if env.caller != "" {
		msg += " The handler calls this writer at " + env.caller + "."
	}
	msg += " OpenAPI documents " + strings.Join(documented, ", ") + "."
	return msg + " Verify an HTTP 200 response and align the schema or writer."
}
