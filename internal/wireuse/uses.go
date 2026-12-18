// Package wireuse finds source evidence for selected Go fields in a Git tree.
// It works on syntax alone. No build, module download or package initialization
// is required. Results are references, not proof of message delivery.
package wireuse

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/gosource"
)

type Field struct{ Dir, Package, Type, Name string }
type Use struct {
	Kind     string `json:"kind"`
	Location string `json:"location"`
	Symbol   string `json:"symbol,omitempty"`
	Helper   string `json:"helper,omitempty"`
	Request  string `json:"request,omitempty"`
	StrictAt string `json:"strict_at,omitempty"`
}

type model struct{ dir, name string }
type lookup struct {
	strictOnly bool
	modules    gosource.Modules
	packages   map[string]string
	targets    map[model]map[string]Field
	found      map[Field][]Use
	helpers    map[function]forwarding
}

const limit = 12

func priority(u Use) int {
	if u.StrictAt != "" {
		return -2
	}
	if u.Request != "" {
		return -1
	}
	switch u.Kind {
	case "JSON decode", "JSON encode":
		return 0
	case "Field initializer", "Field access":
		return 1
	}
	return 2
}

// Keep examples rather than an unbounded list of repeated references.
func (l *lookup) record(f Field, u Use) {
	if l.strictOnly && u.StrictAt == "" {
		return
	}
	list := l.found[f]
	if slices.Contains(list, u) {
		return
	}
	at, _ := slices.BinarySearchFunc(list, u, func(a, b Use) int {
		af, al, _ := strings.Cut(a.Location, ":")
		bf, bl, _ := strings.Cut(b.Location, ":")
		return cmp.Or(cmp.Compare(priority(a), priority(b)), strings.Compare(af, bf), cmp.Compare(len(al), len(bl)), strings.Compare(al, bl), strings.Compare(a.Kind, b.Kind))
	})
	if at < limit {
		list = slices.Insert(list, at, u)
		l.found[f] = list[:min(len(list), limit)]
	}
}

// Find accepts an already restricted tree of production Go files and go.mod
// manifests. Only sources in a changed package or importing it are parsed.
func Find(ctx context.Context, tree fs.FS, fields []Field) (map[Field][]Use, error) {
	return find(ctx, tree, fields, false)
}

// FindStrict needs only explicit strict readers. Skip parsing entire
// directories without a setting. A helper can live in a sibling file.
func FindStrict(ctx context.Context, tree fs.FS, fields []Field) (map[Field][]Use, error) {
	return find(ctx, tree, fields, true)
}

func fieldLookup(fields []Field, strictOnly bool) *lookup {
	l := lookup{strictOnly: strictOnly, modules: gosource.Modules{}, packages: map[string]string{}, targets: map[model]map[string]Field{}, found: map[Field][]Use{}}
	for _, f := range fields {
		l.packages[f.Dir] = f.Package
		m := model{f.Dir, f.Type}
		if l.targets[m] == nil {
			l.targets[m] = map[string]Field{}
		}
		l.targets[m][f.Name] = f
	}
	return &l
}

// PackageStrict checks the production files already loaded for a history
// comparison. Readers in other packages require a full repository review.
func PackageStrict(ctx context.Context, files map[string][]byte, fields []Field) (map[Field][]Use, error) {
	l := fieldLookup(fields, true)
	err := l.inspectPackage(ctx, slices.Sorted(maps.Keys(files)), func(name string) ([]byte, error) {
		return files[name], nil
	})
	return l.found, err
}

func find(ctx context.Context, tree fs.FS, fields []Field, strictOnly bool) (map[Field][]Use, error) {
	l := fieldLookup(fields, strictOnly)
	packages := map[string][]string{}
	err := fs.WalkDir(tree, ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if path.Base(file) == "go.mod" {
			dir := path.Dir(file)
			data, err := readSource(tree, file)
			if err != nil {
				return err
			}
			l.modules[dir] = gosource.ModuleAt(dir, string(data))
		} else if strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go") {
			dir := path.Dir(file)
			packages[dir] = append(packages[dir], file)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	read := func(name string) ([]byte, error) { return readSource(tree, name) }
	for _, files := range packages {
		if err := l.inspectPackage(ctx, files, read); err != nil {
			return nil, err
		}
	}
	for field, uses := range l.found {
		// A type name alone is the weakest signal. Prefer a specific field
		// access or codec when available.
		if priority(uses[0]) < 2 {
			if end := slices.IndexFunc(uses, func(u Use) bool { return priority(u) == 2 }); end != -1 {
				l.found[field] = uses[:end]
			}
		}
	}
	return l.found, nil
}

func readSource(tree fs.FS, name string) ([]byte, error) {
	f, err := tree.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const size = 2 << 20
	data, err := io.ReadAll(io.LimitReader(f, size+1))
	if len(data) > size {
		return nil, nil
	}
	return data, err
}

type source struct {
	*lookup
	path       string
	fs         *token.FileSet
	imports    map[string]string
	jsonAlias  string
	httpAlias  string
	bytesAlias string
	ioAlias    string
	requests   map[*ast.CallExpr]string
	strict     map[*ast.CallExpr]strictRead
	local      bool
	scope      *ast.Scope
	symbol     string
	pkg        string
}

// Inspect one directory at a time. Index wrappers even if they do not
// import a changed model, then revisit just the likely consumers.
func (l *lookup) inspectPackage(ctx context.Context, files []string, read func(string) ([]byte, error)) error {
	if l.strictOnly {
		found := false
		for _, name := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			data, err := read(name)
			if err != nil {
				return err
			}
			if bytes.Contains(data, []byte("DisallowUnknownFields")) {
				found = true
				break
			}
		}
		if !found {
			return nil
		}
	}
	l.helpers = make(map[function]forwarding)
	var consumers []source
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := read(file)
		if err != nil {
			return err
		}
		header, err := parser.ParseFile(token.NewFileSet(), file, data, parser.ImportsOnly|parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		src := source{lookup: l, path: file, fs: token.NewFileSet(), imports: map[string]string{}, pkg: header.Name.Name}
		src.local = l.packages[path.Dir(file)] == src.pkg
		src.readImports(header)
		if src.jsonAlias != "" {
			src.indexHelpers(data)
		}
		if src.local || len(src.imports) > 0 {
			consumers = append(consumers, src)
		}
	}
	for _, src := range consumers {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := read(src.path)
		if err != nil {
			return err
		}
		src.inspect(data)
	}
	return nil
}

func (src *source) readImports(header *ast.File) {
	for _, imp := range header.Imports {
		name, _ := strconv.Unquote(imp.Path.Value)
		dir := src.modules.Resolve(src.path, name)
		alias := src.packages[dir]
		if name == "encoding/json" || name == "net/http" || name == "io" || name == "bytes" {
			alias = path.Base(name)
		}
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if alias == "" || alias == "." || alias == "_" {
			continue
		}
		switch name {
		case "encoding/json":
			src.jsonAlias = alias
			continue
		case "net/http":
			src.httpAlias = alias
			continue
		case "bytes":
			src.bytesAlias = alias
			continue
		case "io":
			src.ioAlias = alias
			continue
		}
		if src.packages[dir] != "" {
			src.imports[alias] = dir
		}
	}
}

func (src *source) inspect(data []byte) {
	// Preserve file-local declaration identity to distinguish aliases and
	// shadowed variables without type-checking dependencies.
	f, err := parser.ParseFile(src.fs, src.path, data, 0)
	if err != nil {
		return
	}
	src.scope = f.Scope
	if bytes.Contains(data, []byte("DisallowUnknownFields")) {
		src.strict = src.strictDecodes(f)
	}
	for _, decl := range f.Decls {
		src.symbol = declarationName(decl)
		src.requests = src.responseRequests(decl)
		ast.Inspect(decl, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if value, kind := src.codec(x); value != nil {
					src.note(src.codecTarget(value, kind), x, kind)
				} else {
					src.forwardedCall(x)
				}
			case *ast.Field:
				src.note(src.element(x.Type), x, "Type reference")
			case *ast.ValueSpec:
				src.note(src.element(x.Type), x, "Type reference")
			case *ast.SelectorExpr:
				if target := src.targets[src.named(valueType(x.X, 0))]; target != nil {
					if field, ok := target[x.Sel.Name]; ok {
						src.record(field, src.use(x.Sel, "Field access"))
					}
				}

			case *ast.CompositeLit:
				src.note(src.element(x.Type), x, "Type reference")
				target := src.targets[src.named(x.Type)]
				if target == nil {
					break
				}
				for _, elem := range x.Elts {
					if kv, ok := elem.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok {
							if field, found := target[id.Name]; found {
								src.record(field, src.use(id, "Field initializer"))
							}
						}
					}
				}
			}
			return true
		})
	}
}

func (s *source) use(n ast.Node, kind string) Use {
	return Use{Kind: kind, Symbol: s.symbol, Location: s.location(n)}
}

func (s *source) location(n ast.Node) string {
	return fmt.Sprintf("%s:%d", s.path, s.fs.PositionFor(n.Pos(), false).Line)
}

func (s *source) note(m model, node ast.Node, kind string) {
	fields := s.targets[m]
	if len(fields) == 0 {
		return
	}
	u := s.use(node, kind)
	if call, ok := node.(*ast.CallExpr); ok {
		u.Request = s.requests[call]
		u.StrictAt = s.strict[call].setting
	}
	for _, f := range fields {
		s.record(f, u)
	}
}

func (s *source) named(expr ast.Expr) model {
	for {
		switch n := ast.Unparen(expr).(type) {
		case *ast.StarExpr:
			expr = n.X
		case *ast.Ident:
			if s.local && (n.Obj == nil || n.Obj.Kind == ast.Typ && s.scope.Lookup(n.Name) == n.Obj) {
				return model{path.Dir(s.path), n.Name}
			}
			return model{}
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && id.Obj == nil && s.imports[id.Name] != "" {
				return model{s.imports[id.Name], n.Sel.Name}
			}
			return model{}
		default:
			return model{}
		}
	}
}

// Codecs visit container elements, whereas a field selector or literal
// initializer only belongs to the named type at that exact level.
func (s *source) element(expr ast.Expr) model {
	for {
		switch t := ast.Unparen(expr).(type) {
		case *ast.StarExpr:
			expr = t.X
		case *ast.ArrayType:
			expr = t.Elt
		case *ast.MapType:
			expr = t.Value
		default:
			return s.named(expr)
		}
	}
}

func (s *source) codecTarget(value ast.Expr, kind string) model {
	typ := valueType(value, 0)
	if kind == "JSON decode" {
		if _, ok := ast.Unparen(typ).(*ast.StarExpr); !ok {
			return model{} // Decode and Unmarshal require a pointer.
		}
	}
	return s.element(typ)
}

// Keep the full declared type until each index or dereference is applied.
// Do not infer a struct from a field name or function/method spelling.
func valueType(expr ast.Expr, depth int) ast.Expr {
	if depth > 6 {
		return nil
	}
	switch n := ast.Unparen(expr).(type) {
	case *ast.UnaryExpr:
		if n.Op == token.AND {
			return &ast.StarExpr{X: valueType(n.X, depth+1)}
		}
	case *ast.StarExpr:
		if ptr, ok := ast.Unparen(valueType(n.X, depth+1)).(*ast.StarExpr); ok {
			return ptr.X
		}
	case *ast.IndexExpr:
		switch container := ast.Unparen(valueType(n.X, depth+1)).(type) {
		case *ast.ArrayType:
			return container.Elt
		case *ast.MapType:
			return container.Value
		case *ast.StarExpr:
			// Indexing implicitly dereferences a pointer to a fixed array.
			if array, ok := ast.Unparen(container.X).(*ast.ArrayType); ok && array.Len != nil {
				return array.Elt
			}
		}
	case *ast.CompositeLit:
		return n.Type
	case *ast.Ident:
		if n.Obj == nil || n.Obj.Kind != ast.Var {
			return nil
		}
		switch d := n.Obj.Decl.(type) {
		case *ast.Field:
			return d.Type
		case *ast.ValueSpec:
			if d.Type != nil {
				return d.Type
			}
			if len(d.Names) == 1 && len(d.Values) == 1 {
				return valueType(d.Values[0], depth+1)
			}
		case *ast.AssignStmt:
			if len(d.Lhs) == 1 && len(d.Rhs) == 1 && d.Tok == token.DEFINE {
				return valueType(d.Rhs[0], depth+1)
			}
		}
	}
	return nil
}

func (s *source) codec(c *ast.CallExpr) (ast.Expr, string) {
	if s.jsonAlias == "" || len(c.Args) == 0 {
		return nil, ""
	}
	if _, ok := s.strict[c]; ok {
		return c.Args[0], "JSON decode"
	}
	f, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, ""
	}
	jsonPkg := func(expr ast.Expr) bool {
		id, ok := expr.(*ast.Ident)
		return ok && id.Obj == nil && id.Name == s.jsonAlias
	}
	if jsonPkg(f.X) {
		switch f.Sel.Name {
		case "Marshal", "MarshalIndent":
			return c.Args[0], "JSON encode"
		case "Unmarshal":
			if len(c.Args) == 2 {
				return c.Args[1], "JSON decode"
			}
		}
	}
	if ctor, ok := f.X.(*ast.CallExpr); ok {
		if method, ok := ctor.Fun.(*ast.SelectorExpr); ok && jsonPkg(method.X) {
			if method.Sel.Name == "NewDecoder" && f.Sel.Name == "Decode" {
				return c.Args[0], "JSON decode"
			}
			if method.Sel.Name == "NewEncoder" && f.Sel.Name == "Encode" {
				return c.Args[0], "JSON encode"
			}
		}
	}
	return nil, ""
}
