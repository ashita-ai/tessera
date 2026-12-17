package discovery

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"reflect"
	"strconv"
	"strings"
)

// A type name is relative to the file that used it. Resolve imports after
// discovery so the order of go.mod, handler and model files does not matter.
type responseRef struct {
	file, imported, name string
}

func (g *goResponses) named(r responseRef) string {
	if r.name == "" {
		return ""
	}
	dir := path.Dir(r.file)
	if r.imported != "" {
		dir = g.modules.Resolve(r.file, r.imported)
		if dir == "" {
			return ""
		}
	}
	return path.Join(dir, r.name)
}

func responseReference(file string, imports map[string]string, expr ast.Expr) responseRef {
	expr = ast.Unparen(expr)
	if ptr, ok := expr.(*ast.StarExpr); ok {
		expr = ast.Unparen(ptr.X)
	}
	switch x := expr.(type) {
	case *ast.Ident:
		return responseRef{file: file, name: x.Name}
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok && pkg.Obj == nil && imports[pkg.Name] != "" && x.Sel.IsExported() {
			return responseRef{file: file, imported: imports[pkg.Name], name: x.Sel.Name}
		}
	}
	return responseRef{}
}

type responseMethod struct{ owner, name string }

// Keep only declarations, never field values, arguments, or AST nodes.
type responseStruct struct {
	keys    *responseMap
	embeds  []responseRef
	members map[string]responseRef
}

type structPayload struct {
	anonymous      *responseStruct
	typ            responseRef
	member, method string
}

// A concrete field on the handler receiver can connect a call to the
// first result of a method. No interface dispatch or name-only matching.
func (g *goResponses) indexResult(file string, imports map[string]string, fn *ast.FuncDecl) {
	if fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Type.Results.NumFields() == 0 || fn.Type.TypeParams.NumFields() != 0 {
		return
	}
	recv := localTypeName(fn.Recv.List[0].Type)
	if recv == "" {
		return
	}
	key := responseMethod{owner: path.Join(path.Dir(file), recv), name: fn.Name.Name}
	ref := responseReference(file, imports, fn.Type.Results.List[0].Type)
	if _, dup := g.returns[key]; dup {
		ref = responseRef{}
	}
	g.returns[key] = ref
}

func goResponseLocation(fset *token.FileSet, n ast.Node) string {
	pos := fset.PositionFor(n.Pos(), false)
	return fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
}

func describeResponseStruct(fset *token.FileSet, file string, imports map[string]string, st *ast.StructType) *responseStruct {
	if len(st.Fields.List) > 128 {
		return nil
	}
	m := &responseMap{location: goResponseLocation(fset, st), keys: map[string]string{}, declared: true}
	out := &responseStruct{keys: m}
	for _, field := range st.Fields.List {
		ref := responseReference(file, imports, field.Type)
		if len(field.Names) == 0 {
			// Only a non-pointer value with no tag can be flattened.
			// An embedded pointer can omit every promoted field at once.
			_, ptr := ast.Unparen(field.Type).(*ast.StarExpr)
			if field.Tag != nil || ptr || ref.name == "" {
				return nil
			}
			out.embeds = append(out.embeds, ref)
			continue
		}
		for _, id := range field.Names {
			if ref.name != "" && id.Name != "_" {
				if out.members == nil {
					out.members = map[string]responseRef{}
				}
				out.members[id.Name] = ref
			}
			if !id.IsExported() {
				continue
			}
			tag := ""
			if field.Tag != nil {
				raw, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					return nil
				}
				name, ok := reflect.StructTag(raw).Lookup("json")
				if !ok && strings.Contains(raw, "json:") {
					return nil
				}
				tag = name
			}
			if tag == "-" {
				continue
			}
			name, opts, _ := strings.Cut(tag, ",")
			if name == "" {
				name = id.Name
			}
			if !responseMapKey.MatchString(name) || m.keys[name] != "" || len(m.keys) >= 128 {
				return nil
			}
			m.keys[name] = goResponseLocation(fset, id)
			for opt := range strings.SplitSeq(opts, ",") {
				switch opt {
				case "omitempty", "omitzero":
					if m.optional == nil {
						m.optional = map[string]bool{}
					}
					m.optional[name] = true
				case "", "string":
				default:
					return nil
				}
			}
		}
	}
	return out
}

// A broken sibling can hide a custom encoder or a second declaration.
func (g *goResponses) incompleteFile(file string) {
	if g.incomplete == nil {
		g.incomplete = map[string]bool{}
	}
	g.incomplete[path.Dir(file)] = true
}

// Methods can be declared through an alias to a local type. Resolve
// their targets once, after all files have been inspected.
func (g *goResponses) resolveAliases() {
	for key := range g.custom {
		for next := g.aliases[key]; next != "" && !g.custom[next]; next = g.aliases[next] {
			g.custom[next] = true
		}
	}
}

func (g *goResponses) structKeys(p *structPayload) *responseMap {
	if p == nil {
		return nil
	}
	st := p.anonymous
	if st == nil {
		key := g.named(p.typ)
		if p.member != "" {
			receiver := g.models[key]
			if receiver == nil || g.incomplete[path.Dir(key)] {
				return nil
			}
			key = g.named(receiver.members[p.member])
		}
		if p.method != "" {
			if key == "" || g.incomplete[path.Dir(key)] {
				return nil
			}
			key = g.named(g.returns[responseMethod{key, p.method}])
		}
		if g.custom[key] || g.incomplete[path.Dir(key)] {
			return nil
		}
		st = g.models[key]
	}
	if st == nil {
		return nil
	}
	if len(st.embeds) == 0 {
		return st.keys
	}
	// Reject promoted-name conflicts even if encoding/json would resolve
	// some of them by depth. Only flatten a single level.
	m := &responseMap{location: st.keys.location, declared: true, keys: map[string]string{}, optional: map[string]bool{}}
	merge := func(keys *responseMap) bool {
		for key, loc := range keys.keys {
			if m.keys[key] != "" || len(m.keys) >= 128 {
				return false
			}
			m.keys[key] = loc
			m.optional[key] = keys.optional[key]
		}
		return true
	}
	if !merge(st.keys) {
		return nil
	}
	for _, embed := range st.embeds {
		key := g.named(embed)
		part := g.models[key]
		if part == nil || g.custom[key] || g.incomplete[path.Dir(key)] || len(part.embeds) > 0 || !merge(part.keys) {
			return nil
		}
	}
	return m
}

// Follow one short declaration in the handler block. Limiting the binding
// to its declaration and one use rejects writes, escapes and aliasing.
func responseInitializer(x ast.Expr, direct map[ast.Stmt]bool, uses map[*ast.Object]int) ast.Expr {
	id, ok := x.(*ast.Ident)
	if !ok || id.Obj == nil || uses[id.Obj] != 2 {
		return x
	}
	stmt, ok := id.Obj.Decl.(*ast.AssignStmt)
	if !ok || !direct[stmt] || stmt.Tok != token.DEFINE || len(stmt.Rhs) != 1 || len(stmt.Lhs) == 0 {
		return x
	}
	first, ok := stmt.Lhs[0].(*ast.Ident)
	if !ok || first.Obj != id.Obj {
		return x
	}
	return stmt.Rhs[0]
}

func typedPayload(fset *token.FileSet, fn *ast.FuncDecl, imports map[string]string, x ast.Expr) *structPayload {
	file := fset.PositionFor(fn.Pos(), false).Filename
	if addr, ok := x.(*ast.UnaryExpr); ok && addr.Op == token.AND {
		x = addr.X
	}
	switch x := x.(type) {
	case *ast.CompositeLit:
		if st, ok := x.Type.(*ast.StructType); ok {
			return &structPayload{anonymous: describeResponseStruct(fset, file, imports, st)}
		}
		if id, ok := x.Type.(*ast.Ident); ok && id.Obj != nil && id.Obj.Pos() > fn.Pos() && id.Obj.Pos() < fn.End() {
			return nil
		}
		if ref := responseReference(file, imports, x.Type); ref.name != "" {
			return &structPayload{typ: ref}
		}
	case *ast.CallExpr:
		method, ok := x.Fun.(*ast.SelectorExpr)
		if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
			return nil
		}
		recv := fn.Recv.List[0]
		owner := method.X
		member := ""
		if sel, ok := owner.(*ast.SelectorExpr); ok {
			owner, member = sel.X, sel.Sel.Name
		}
		id, ok := owner.(*ast.Ident)
		if ok && id.Obj != nil && id.Obj == recv.Names[0].Obj {
			return &structPayload{typ: responseReference(file, imports, recv.Type), member: member, method: method.Sel.Name}
		}
	}
	return nil
}
