package wire

import (
	"go/ast"
	"path"
	"strconv"
	"strings"
)

// EmbeddedSource is an import to check against the tracked target tree.
// Import strings are lookup inputs only and stay out of reports.
type EmbeddedSource struct {
	File, Import, Package, Type, Location string
	pointer                               bool
}

// EmbeddedTag is a matching declaration, not a prediction of promotion.
// Pointers, shadowing and codecs can still change the JSON response.
type EmbeddedTag struct {
	Embedding   string `json:"embedding"`
	Symbol      string `json:"symbol"`
	Declaration string `json:"declaration"`
}

// Follow a single anonymous imported type, with no explicit JSON name.
// Multiple embeddings can compete for the same promoted field.
func (p *sourcePackage) importedEmbedding(name string) *EmbeddedSource {
	def := p.types[name]
	st, ok := ast.Unparen(def.Type).(*ast.StructType)
	if !ok || def.TypeParams != nil || p.problems[name] != embedProblem {
		return nil
	}
	var embedded *ast.SelectorExpr
	pointer := false
	for _, field := range st.Fields.List {
		if len(field.Names) != 0 {
			continue
		}
		if tag, _ := jsonTag(field); tag != "" || embedded != nil {
			return nil
		}
		x := ast.Unparen(field.Type)
		if ptr, ok := x.(*ast.StarExpr); ok {
			pointer = true
			x = ast.Unparen(ptr.X)
		}
		embedded, ok = x.(*ast.SelectorExpr)
		if !ok || !embedded.Sel.IsExported() {
			return nil
		}
	}
	if embedded == nil {
		return nil
	}
	id, ok := embedded.X.(*ast.Ident)
	if !ok {
		return nil
	}
	file := p.files.PositionFor(embedded.Pos(), false).Filename
	var ref *EmbeddedSource
	for _, spec := range p.imports[file] {
		value, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil
		}
		pkg, alias := path.Base(value), path.Base(value)
		if spec.Name != nil {
			alias, pkg = spec.Name.Name, ""
		}
		if alias != id.Name {
			continue
		}
		if ref != nil {
			return nil
		}
		ref = &EmbeddedSource{File: file, Import: value, Package: pkg, Type: embedded.Sel.Name, Location: p.location(embedded), pointer: pointer}
	}
	return ref
}

// LinkEmbeddedTags records direct, unique, explicitly tagged declarations
// in one imported package. It never clears the comparison issue.
func (issue *Issue) LinkEmbeddedTags(files map[string][]byte) {
	ref := issue.Embedding
	if ref == nil || len(files) == 0 {
		return
	}
	p := parsePackage(nil, files, "current", &Result{})
	if p == nil || (ref.Package != "" && p.name != ref.Package) || p.types[ref.Type] == nil || p.problems[ref.Type] != "" {
		return
	}
	def := p.types[ref.Type]
	st, ok := ast.Unparen(def.Type).(*ast.StructType)
	if !ok || def.TypeParams != nil || def.Assign.IsValid() {
		return
	}
	fields := map[string]*ast.Ident{}
	counts := map[string]int{}
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			return
		}
		tag, _ := jsonTag(f)
		if tag == "-" {
			continue
		}
		key, _, _ := strings.Cut(tag, ",")
		for _, id := range f.Names {
			if !id.IsExported() {
				continue
			}
			if !validName(key) {
				counts[foldKey(id.Name)]++
				continue
			}
			counts[foldKey(key)]++
			fields[key] = id
		}
	}
	for i, tag := range issue.RemovedTags {
		if field := fields[tag.Key]; field != nil && counts[foldKey(tag.Key)] == 1 {
			issue.RemovedTags[i].Embedded = &EmbeddedTag{Embedding: ref.Location, Symbol: p.name + "." + ref.Type + "." + field.Name, Declaration: p.location(field)}
		}
	}
}
