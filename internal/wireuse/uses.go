// Package wireuse finds source evidence for selected Go fields in a Git tree.
// It works on syntax alone. No build, module download or package initialization
// is required. Results are references, not proof of message delivery.
package wireuse

import (
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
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
}

type model struct{ dir, name string }
type lookup struct {
	modules  gosource.Modules
	packages map[string]string
	targets  map[model]map[string]Field
	found    map[Field][]Use
	helpers  map[function]forwarding
}

const limit = 12

func priority(u Use) int {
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
	l := lookup{modules: gosource.Modules{}, packages: map[string]string{}, targets: map[model]map[string]Field{}, found: map[Field][]Use{}}
	for _, f := range fields {
		l.packages[f.Dir] = f.Package
		m := model{f.Dir, f.Type}
		if l.targets[m] == nil {
			l.targets[m] = map[string]Field{}
		}
		l.targets[m][f.Name] = f
	}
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
	for _, files := range packages {
		if err := l.inspectPackage(ctx, tree, files); err != nil {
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
	path      string
	fs        *token.FileSet
	imports   map[string]string
	jsonAlias string
	local     bool
	scope     *ast.Scope
	symbol    string
	pkg       string
}

// Inspect one directory at a time. Index wrappers even if they do not
// import a changed model, then revisit just the likely consumers.
func (l *lookup) inspectPackage(ctx context.Context, tree fs.FS, files []string) error {
	l.helpers = make(map[function]forwarding)
	var consumers []source
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := readSource(tree, file)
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
		data, err := readSource(tree, src.path)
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
		if name == "encoding/json" {
			alias = "json"
		}
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if alias == "" || alias == "." || alias == "_" {
			continue
		}
		if name == "encoding/json" {
			src.jsonAlias = alias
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
	for _, decl := range f.Decls {
		src.symbol = declarationName(decl)
		ast.Inspect(decl, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if value, kind := src.codec(x); value != nil {
					src.note(src.value(value, 0), x, kind)
				} else {
					src.forwardedCall(x)
				}
			case *ast.Field:
				src.note(src.named(x.Type), x, "Type reference")
			case *ast.ValueSpec:
				src.note(src.named(x.Type), x, "Type reference")
			case *ast.SelectorExpr:
				if target := src.targets[src.value(x.X, 0)]; target != nil {
					if field, ok := target[x.Sel.Name]; ok {
						src.record(field, src.use(x.Sel, "Field access"))
					}
				}

			case *ast.CompositeLit:
				src.note(src.named(x.Type), x, "Type reference")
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
	return Use{Kind: kind, Symbol: s.symbol, Location: fmt.Sprintf("%s:%d", s.path, s.fs.PositionFor(n.Pos(), false).Line)}
}
func (s *source) note(m model, node ast.Node, kind string) {
	for _, f := range s.targets[m] {
		s.record(f, s.use(node, kind))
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

// Resolve explicit parameter types, var declarations and direct initializers.
// Do not infer a struct from a field name or function/method spelling.
func (s *source) value(expr ast.Expr, depth int) model {
	if depth > 6 {
		return model{}
	}
	switch n := ast.Unparen(expr).(type) {
	case *ast.UnaryExpr:
		if n.Op == token.AND {
			return s.value(n.X, depth+1)
		}
	case *ast.StarExpr:
		return s.value(n.X, depth+1)
	case *ast.CompositeLit:
		return s.named(n.Type)
	case *ast.Ident:
		if n.Obj == nil || n.Obj.Kind != ast.Var {
			return model{}
		}
		switch d := n.Obj.Decl.(type) {
		case *ast.Field:
			return s.named(d.Type)
		case *ast.ValueSpec:
			if d.Type != nil {
				return s.named(d.Type)
			}
			if len(d.Names) == 1 && len(d.Values) == 1 {
				return s.value(d.Values[0], depth+1)
			}
		case *ast.AssignStmt:
			if len(d.Lhs) == 1 && len(d.Rhs) == 1 && d.Tok == token.DEFINE {
				return s.value(d.Rhs[0], depth+1)
			}
		}
	}
	return model{}
}

func (s *source) codec(c *ast.CallExpr) (ast.Expr, string) {
	if s.jsonAlias == "" || len(c.Args) == 0 {
		return nil, ""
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
