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
)

// Record compact facts while walking the same Go syntax trees as the route
// scanner. No packages are built, loaded from the network or executed.
type goResponses struct {
	modules       map[string]string
	registrations map[string]string
	functions     map[string]*responseFunc
	structs       map[string]map[string]string
	custom        map[string]bool
}

type responseFunc struct {
	location string
	helpers  []string
	// Only a direct literal encoded to the handler's ResponseWriter qualifies.
	typ, importPath string
	fields          []string
}

type responseEnvelope struct {
	location string
	fields   []string
}

func (g *goResponses) module(file, content string) {
	for _, line := range strings.Split(content, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == "module" {
			if g.modules == nil {
				g.modules = map[string]string{}
			}
			g.modules[strings.Trim(f[1], "\"")] = path.Dir(file)
			return
		}
	}
}

func (g *goResponses) register(file string, line int, handler ast.Expr) {
	// A handler is often wrapped by middleware or http.HandlerFunc.
	for {
		call, ok := handler.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			break
		}
		handler = call.Args[0]
	}
	name := ""
	switch h := handler.(type) {
	case *ast.Ident:
		name = h.Name
	case *ast.SelectorExpr:
		name = h.Sel.Name
	}
	if name != "" {
		if g.registrations == nil {
			g.registrations = map[string]string{}
		}
		key := fmt.Sprintf("%s:%d", file, line)
		if _, exists := g.registrations[key]; exists {
			name = ""
		}
		g.registrations[key] = path.Join(path.Dir(file), name)
	}
}

func (g *goResponses) inspect(fset *token.FileSet, file *ast.File, filename string) {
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
		g.structs = map[string]map[string]string{}
		g.custom = map[string]bool{}
		g.functions = map[string]*responseFunc{}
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
				st, ok := t.Type.(*ast.StructType)
				if !ok {
					continue
				}
				key := path.Join(dir, t.Name.Name)
				if _, exists := g.structs[key]; exists {
					g.structs[key] = nil
					continue
				}
				fields := map[string]string{}
				for _, f := range st.Fields.List {
					if len(f.Names) != 1 || !f.Names[0].IsExported() || f.Tag == nil {
						continue
					}
					tag, _ := strconv.Unquote(f.Tag.Value)
					name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
					if name != "" && name != "-" {
						fields[f.Names[0].Name] = name
					}
				}
				if len(fields) > 0 {
					g.structs[key] = fields
				}
			}
		case *ast.FuncDecl:
			if decl.Name.Name == "MarshalJSON" && decl.Recv != nil && len(decl.Recv.List) == 1 {
				x := decl.Recv.List[0].Type
				if ptr, ok := x.(*ast.StarExpr); ok {
					x = ptr.X
				}
				if id, ok := x.(*ast.Ident); ok {
					g.custom[path.Join(dir, id.Name)] = true
				}
			}
			if decl.Body == nil || len(decl.Type.Params.List) == 0 {
				continue
			}
			first := decl.Type.Params.List[0]
			if len(first.Names) != 1 || !fromPackage(first.Type, imports, "net/http", "ResponseWriter") {
				continue
			}
			key := path.Join(dir, decl.Name.Name)
			if _, dup := g.functions[key]; dup {
				g.functions[key] = nil
				continue
			}
			g.functions[key] = inspectResponse(fset, decl, first.Names[0].Name, imports)
		}
	}
}

func fromPackage(x ast.Expr, imports map[string]string, pkg, name string) bool {
	ref, ok := x.(*ast.SelectorExpr)
	if !ok || ref.Sel.Name != name {
		return false
	}
	id, ok := ref.X.(*ast.Ident)
	return ok && imports[id.Name] == pkg
}

func inspectResponse(fset *token.FileSet, fn *ast.FuncDecl, writer string, imports map[string]string) *responseFunc {
	result := &responseFunc{}
	valid := true
	isWriter := func(x ast.Expr) bool { id, ok := x.(*ast.Ident); return ok && id.Name == writer }
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if _, nested := node.(*ast.FuncLit); nested {
			return false
		}
		c, ok := node.(*ast.CallExpr)
		if !ok || len(c.Args) == 0 {
			return true
		}
		if helper, ok := c.Fun.(*ast.Ident); ok && isWriter(c.Args[0]) {
			result.helpers = append(result.helpers, helper.Name)
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if sel.Sel.Name == "WriteHeader" && isWriter(sel.X) {
			status, lit := c.Args[0].(*ast.BasicLit)
			if !(lit && status.Value == "200") && !fromPackage(c.Args[0], imports, "net/http", "StatusOK") {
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
		lit, ok := obj.(*ast.CompositeLit)
		if !ok {
			return false
		}
		switch t := lit.Type.(type) {
		case *ast.Ident:
			result.typ = t.Name
		case *ast.SelectorExpr:
			if id, ok := t.X.(*ast.Ident); ok && imports[id.Name] != "" {
				result.typ = t.Sel.Name
				result.importPath = imports[id.Name]
			}
		}
		for _, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					result.fields = append(result.fields, id.Name)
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
	name := g.registrations[location]
	handler := g.functions[name]
	if handler == nil {
		return responseEnvelope{}
	}
	dir := path.Dir(name)
	literal := handler
	for _, helper := range handler.helpers {
		fn := g.functions[path.Join(dir, helper)]
		if fn == nil || fn.typ == "" {
			continue
		}
		if literal.location != "" {
			return responseEnvelope{}
		}
		literal = fn
	}
	if literal.typ == "" {
		return responseEnvelope{}
	}
	if literal.importPath != "" {
		longest := 0
		for module, root := range g.modules {
			if strings.HasPrefix(literal.importPath, module+"/") && len(module) > longest {
				dir = path.Join(root, strings.TrimPrefix(literal.importPath, module+"/"))
				longest = len(module)
			}
		}
		if longest == 0 {
			return responseEnvelope{}
		}
	}
	key := path.Join(dir, literal.typ)
	if g.custom[key] {
		return responseEnvelope{}
	}
	var fields []string
	for _, field := range literal.fields {
		if tag := g.structs[key][field]; tag != "" {
			fields = append(fields, tag)
		}
	}
	return responseEnvelope{location: literal.location, fields: fields}
}

// A single shared name is weak evidence. Look for a group of fields
// documented under the same parent yet serialized at the top level.
func misplacedFields(env responseEnvelope, route documentedRoute) string {
	if len(env.fields) < 3 || !slices.Contains(route.op.StatusCodes, "200") {
		return ""
	}
	for _, code := range route.op.StatusCodes {
		if code != "200" && strings.HasPrefix(code, "2") {
			return ""
		}
	}
	names := map[string]bool{}
	for _, field := range route.op.ResponseFields {
		names[field] = true
	}
	moved := map[string][]string{}
	for _, field := range route.op.ResponseFields {
		parent, leaf, ok := strings.Cut(field, ".")
		if !ok || names[leaf] || !slices.Contains(env.fields, parent) || !slices.Contains(env.fields, leaf) {
			continue
		}
		moved[parent] = append(moved[parent], leaf)
	}
	for _, parent := range sortedKeys(moved) {
		if len(moved[parent]) >= 2 {
			return fmt.Sprintf("Go encodes %s at the top level. OpenAPI lists them under %q. Check a successful JSON response against the document.", strings.Join(moved[parent], ", "), parent)
		}
	}
	return ""
}
