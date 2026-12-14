package wire

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type sourcePackage struct {
	name     string
	files    *token.FileSet
	types    map[string]*ast.TypeSpec
	problems map[string]string
	tagged   map[string]bool
}

const (
	customCodec   = "custom encoding methods"
	duplicateType = "multiple type declarations"
	maxShapeDepth = 16
)

func parsePackage(files map[string][]byte, version string, result *Result) *sourcePackage {
	p := &sourcePackage{
		files: token.NewFileSet(), types: map[string]*ast.TypeSpec{},
		problems: map[string]string{}, tagged: map[string]bool{},
	}
	valid := true
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".pb.go") {
			continue
		}
		// A typed []byte, even if nil, keeps the parser from opening path.
		base := p.files.Base()
		file, err := parser.ParseFile(p.files, path, files[path], parser.SkipObjectResolution)
		if err != nil {
			line := 1
			if errs, ok := err.(scanner.ErrorList); ok && len(errs) > 0 {
				line = p.files.PositionFor(token.Pos(base+errs[0].Pos.Offset), false).Line
			}
			result.Issues = append(result.Issues, Issue{fmt.Sprintf("%s:%d", path, line), "Could not parse " + version + " Go source. Skipped package."})
			valid = false
			continue
		}
		if p.name != "" && p.name != file.Name.Name {
			result.Issues = append(result.Issues, Issue{p.location(file.Name), "Multiple packages in " + version + " Go source. Skipped package."})
			valid = false
			continue
		}
		p.name = file.Name.Name
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					p.addType(spec.(*ast.TypeSpec))
				}
			case *ast.FuncDecl:
				if d.Recv == nil || len(d.Recv.List) != 1 {
					continue
				}
				switch d.Name.Name {
				case "MarshalJSON", "UnmarshalJSON", "MarshalText", "UnmarshalText", "MarshalJSONTo", "UnmarshalJSONFrom":
					if name := localName(d.Recv.List[0].Type); p.problems[name] == "" {
						p.problems[name] = customCodec
					}
				}
			}
		}
	}
	if !valid {
		return nil // A broken sibling could hide a custom codec or a duplicate declaration.
	}
	// Methods can be declared using a local alias as the receiver.
	for name, reason := range p.problems {
		if reason != customCodec {
			continue
		}
		for t := p.types[name]; t != nil && t.Assign.IsValid(); {
			target := localName(t.Type)
			if target == "" || p.problems[target] != "" {
				break
			}
			p.problems[target] = reason
			t = p.types[target]
		}
	}
	return p
}

func (p *sourcePackage) addType(t *ast.TypeSpec) {
	name := t.Name.Name
	if p.types[name] != nil {
		p.problems[name] = duplicateType
	}
	p.types[name] = t
	if st, ok := ast.Unparen(t.Type).(*ast.StructType); ok {
		for _, f := range st.Fields.List {
			if _, tagged := jsonTag(f); tagged {
				p.tagged[name] = true
			}
			// An embedded type can promote both fields and codec methods,
			// even when the field has a JSON tag of its own.
			if len(f.Names) == 0 && p.problems[name] == "" {
				p.problems[name] = "embedded type could promote fields or a custom codec"
			}
		}
	}
}

// Print without source positions so a file move or reformat of an opaque
// type does not generate an unrelated coverage warning.
func (p *sourcePackage) declaration(name string) string {
	var out strings.Builder
	_ = printer.Fprint(&out, token.NewFileSet(), p.types[name])
	return out.String()
}

func (p *sourcePackage) location(node ast.Node) string {
	pos := p.files.PositionFor(node.Pos(), false)
	return fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
}

func localName(expr ast.Expr) string {
	for {
		switch t := ast.Unparen(expr).(type) {
		case *ast.Ident:
			return t.Name
		case *ast.StarExpr:
			expr = t.X
		case *ast.IndexExpr:
			expr = t.X
		case *ast.IndexListExpr:
			expr = t.X
		default:
			return ""
		}
	}
}

func (p *sourcePackage) message(name string) message {
	t := p.types[name]
	m := message{
		location: p.location(t.Name), problem: p.problems[name],
		fields: map[string]field{}, folded: map[string]string{}, ignored: map[string]string{},
	}
	if m.problem != "" {
		return m
	}
	st, ok := ast.Unparen(t.Type).(*ast.StructType)
	if !ok {
		m.problem = "type is not a direct struct declaration"
		return m
	}
	for _, f := range st.Fields.List {
		tag, _ := jsonTag(f)
		keyName, opts, _ := strings.Cut(tag, ",")
		if !validName(keyName) {
			keyName = ""
		}
		shape := p.shape(f.Type, 0)
		limits := p.constraint(f.Type)
		if shape != "" && slices.Contains(strings.Split(opts, ","), "string") && p.quotedScalar(f.Type) {
			// The outer token is a string, but its contents must themselves
			// be JSON. In particular "demo" and "\"demo\"" are different.
			shape = "quoted " + shape
		}
		for _, id := range f.Names {
			if !id.IsExported() {
				continue
			}
			if tag == "-" {
				m.ignored[id.Name] = p.location(id)
				continue
			}
			key := keyName
			if key == "" {
				key = id.Name
			}
			if _, duplicate := m.fields[key]; duplicate {
				m.problem = "conflicting JSON keys"
				continue
			}
			m.fields[key] = field{constraint: limits, name: id.Name, key: key, shape: shape, location: p.location(id)}
			if folded := foldKey(key); m.folded[folded] == "" {
				m.folded[folded] = key
			}
		}
	}
	return m
}

// For a field with a known shape, encoding/json honors ,string only on
// scalar types, following at most one unnamed pointer. A []byte also
// produces a JSON string, but it ignores this option.
func (p *sourcePackage) quotedScalar(expr ast.Expr) bool {
	allowPointer := true
	for depth := 0; depth <= maxShapeDepth; depth++ {
		switch t := ast.Unparen(expr).(type) {
		case *ast.StarExpr:
			if !allowPointer {
				return false
			}
			allowPointer = false
			expr = t.X
		case *ast.Ident:
			def := p.types[t.Name]
			if def == nil {
				return true // Known primitive.
			}
			if !def.Assign.IsValid() {
				allowPointer = false
			}
			expr = def.Type
		default:
			return false
		}
	}
	return false
}

func jsonTag(f *ast.Field) (string, bool) {
	if f.Tag == nil {
		return "", false
	}
	raw, _ := strconv.Unquote(f.Tag.Value)
	return reflect.StructTag(raw).Lookup("json")
}

// encoding/json falls back to the Go name on invalid tag names.
func validName(key string) bool {
	for _, r := range key {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", r) {
			return false
		}
	}
	return key != ""
}

// Only compare known JSON kinds. In particular, imported types, generic
// parameters and custom encoders have no statically guaranteed shape.
func (p *sourcePackage) shape(expr ast.Expr, depth int) string {
	if depth > maxShapeDepth {
		return ""
	}
	switch t := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if p.problems[t.Name] != "" {
			return ""
		}
		if def := p.types[t.Name]; def != nil {
			// Named structs were already checked for embedding in addType.
			// Avoid walking all their fields on each reference.
			if _, ok := ast.Unparen(def.Type).(*ast.StructType); ok {
				return "object"
			}
			return p.shape(def.Type, depth+1)
		}
		switch t.Name {
		case "bool":
			return "boolean"
		case "string":
			return "string"
		case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "byte", "rune", "float32", "float64":
			return "number"
		}
	case *ast.StarExpr:
		return p.shape(t.X, depth+1)
	case *ast.StructType:
		for _, f := range t.Fields.List {
			if len(f.Names) == 0 {
				return "" // An embedded type may provide its own encoding.
			}
		}
		return "object"
	case *ast.MapType:
		return "object"
	case *ast.ArrayType:
		if t.Len == nil && p.byteElement(t.Elt) {
			return "string"
		}
		if elem := p.shape(t.Elt, depth+1); elem != "" {
			return "array<" + elem + ">"
		}
		return "array"
	}
	return ""
}

// encoding/json treats slices of bytes (including locally defined byte
// types) as base64 strings. Fixed-length byte arrays remain JSON arrays.
func (p *sourcePackage) byteElement(expr ast.Expr) bool {
	for range maxShapeDepth {
		id, ok := ast.Unparen(expr).(*ast.Ident)
		if !ok || p.problems[id.Name] != "" {
			return false
		}
		if def := p.types[id.Name]; def != nil {
			expr = def.Type
			continue
		}
		return id.Name == "byte" || id.Name == "uint8"
	}
	return false
}

func incompatible(a, b string) bool {
	if a == "" || b == "" || a == b {
		return false
	}
	if strings.HasPrefix(a, "array") && strings.HasPrefix(b, "array") {
		if a == "array" || b == "array" {
			return false
		}
		return incompatible(a[6:len(a)-1], b[6:len(b)-1])
	}
	return true
}
