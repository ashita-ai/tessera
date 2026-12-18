package wire

import (
	"bytes"
	"go/ast"
	"maps"
	"path"
)

// StablePackage holds only potential JSON keys. A missing entry leaves
// the embedding unresolved, even if some direct declarations were found.
type StablePackage struct {
	name   string
	fields map[string]map[string]string
}

// StableEmbeddings indexes exported structs defined in unchanged source
// files. A sibling may add a codec, so check both complete tracked packages.
// Avoid retaining source or syntax trees across lookups.
func StableEmbeddings(before, after map[string][]byte) *StablePackage {
	if len(before) == 0 || len(after) == 0 {
		return nil
	}
	old := parsePackage(nil, before, "baseline", &Result{})
	next := old
	if !maps.EqualFunc(before, after, bytes.Equal) {
		next = parsePackage(nil, after, "current", &Result{})
	}
	if old == nil || next == nil || old.name != next.name {
		return nil
	}
	stable := map[string]bool{}
	for file, data := range before {
		stable[file] = bytes.Equal(data, after[file]) && !bytes.Contains(data, []byte("//go:build")) && !bytes.Contains(data, []byte("// +build"))
	}
	pkg := &StablePackage{name: old.name, fields: map[string]map[string]string{}}
	for name, def := range old.types {
		if !def.Name.IsExported() || def.TypeParams != nil || def.Assign.IsValid() || old.problems[name] != "" || next.problems[name] != "" {
			continue
		}
		st, ok := ast.Unparen(def.Type).(*ast.StructType)
		if !ok || !directStruct(st) {
			continue
		}
		file := old.files.PositionFor(def.Pos(), false).Filename
		if !stable[file] {
			continue
		}
		if m := old.message(name); m.problem == "" {
			pkg.fields[name] = m.folded
		}
	}
	return pkg
}

func directStruct(st *ast.StructType) bool {
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			return false
		}
	}
	return true
}

// When an imported type is unchanged we can compare only the wrapper
// fields, provided no promoted key participates in either side's lookup.
// A new embed, a changed pointer, competing fields or an opaque codec still
// requires a full decoder check.
func disjointFields(old, next *sourcePackage, name string, stable StableImport) (message, message, bool) {
	a, b := old.importedEmbedding(name), next.importedEmbedding(name)
	if a == nil || b == nil || a.Import != b.Import || a.Type != b.Type || a.Package != b.Package ||
		a.pointer != b.pointer || path.Dir(a.File) != path.Dir(b.File) ||
		old.types[name].Assign.IsValid() || next.types[name].Assign.IsValid() ||
		genericPart(old.types[name]) != genericPart(next.types[name]) {
		return message{}, message{}, false
	}
	target := stable(*b)
	if target == nil || b.Package != "" && target.name != b.Package || target.fields[b.Type] == nil {
		return message{}, message{}, false
	}
	left, right := old.structFields(name, true), next.structFields(name, true)
	if left.problem != "" || right.problem != "" {
		return message{}, message{}, false
	}
	for key := range target.fields[b.Type] {
		if left.folded[key] != "" || right.folded[key] != "" {
			return message{}, message{}, false
		}
	}
	return left, right, true
}

// Generic wrappers commonly put a slice of T beside pagination metadata.
// Compare the metadata only if the parameter list and all fields referring
// to it are unchanged. Do not assume any JSON shape for T (even []T can
// encode as a string when T is byte). Leave cached syntax trees intact.
func genericPart(def *ast.TypeSpec) string {
	if def.TypeParams == nil {
		return ""
	}
	params := parameters(def)
	var fields []*ast.Field
	for _, field := range ast.Unparen(def.Type).(*ast.StructType).Fields.List {
		if params.usedBy(field.Type) {
			fields = append(fields, field)
		}
	}
	part := *def
	part.Type = &ast.StructType{Fields: &ast.FieldList{List: fields}}
	return declaration(&part)
}
