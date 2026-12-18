package wire

import (
	"fmt"
	"go/ast"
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
	imports  map[string][]*ast.ImportSpec
	name     string
	files    *token.FileSet
	types    map[string]*ast.TypeSpec
	problems map[string]string
	tagged   map[string]bool
	codecs   map[string][]*ast.FuncDecl
}

const (
	customCodec   = "custom encoding methods"
	duplicateType = "multiple type declarations"
	embedProblem  = "embedded type could promote fields or a custom codec"
	maxShapeDepth = 16
	maxEmbedDepth = 4
)

func parsePackage(cache *ParseCache, files map[string][]byte, version string, result *Result) *sourcePackage {
	p := &sourcePackage{
		imports: map[string][]*ast.ImportSpec{}, files: cache.fileSet(), types: map[string]*ast.TypeSpec{},
		problems: map[string]string{}, tagged: map[string]bool{},
	}
	var methods []*ast.FuncDecl
	valid := true
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".pb.go") {
			continue
		}
		// A typed []byte, even if nil, keeps the parser from opening path.
		base := p.files.Base()
		file, err := cache.parse(p.files, path, files[path])
		if err != nil {
			line := 1
			if errs, ok := err.(scanner.ErrorList); ok && len(errs) > 0 {
				line = p.files.PositionFor(token.Pos(base+errs[0].Pos.Offset), false).Line
			}
			result.Issues = append(result.Issues, Issue{Location: fmt.Sprintf("%s:%d", path, line), Message: "Could not parse " + version + " Go source. Skipped package."})
			valid = false
			continue
		}
		if p.name != "" && p.name != file.Name.Name {
			result.Issues = append(result.Issues, Issue{Location: p.location(file.Name), Message: "Multiple packages in " + version + " Go source. Skipped package."})
			valid = false
			continue
		}
		p.name = file.Name.Name
		p.imports[path] = file.Imports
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
				if CodecReceiver(d) != "" {
					methods = append(methods, d)
				}
			}
		}
	}
	if !valid {
		return nil // A broken sibling could hide a custom codec or a duplicate declaration.
	}
	p.recordCodecs(methods)
	p.resolveEmbeds()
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
		}
	}
}

func embedIdentName(expr ast.Expr) string {
	expr = ast.Unparen(expr)
	if ptr, ok := expr.(*ast.StarExpr); ok {
		expr = ast.Unparen(ptr.X)
	}
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// embedTarget resolves an anonymous embedded field expression to a same-package
// struct declaration without custom codecs or duplicate definitions. Cross-package
// types, interfaces, generics, double pointers, and non-struct types fail closed.
func (p *sourcePackage) embedTarget(expr ast.Expr) (string, *ast.StructType, bool) {
	expr = ast.Unparen(expr)
	sawPtr := false
	if ptr, ok := expr.(*ast.StarExpr); ok {
		sawPtr = true
		expr = ast.Unparen(ptr.X)
	}
	id, ok := expr.(*ast.Ident)
	if !ok {
		return "", nil, false
	}
	cur := id.Name
	seen := map[string]bool{}
	for range maxShapeDepth {
		if seen[cur] || p.problems[cur] != "" {
			return "", nil, false
		}
		seen[cur] = true
		def := p.types[cur]
		if def == nil || def.TypeParams != nil {
			return "", nil, false
		}
		if def.Assign.IsValid() {
			nextExpr := ast.Unparen(def.Type)
			if ptr, ok := nextExpr.(*ast.StarExpr); ok {
				if sawPtr {
					return "", nil, false
				}
				sawPtr = true
				nextExpr = ast.Unparen(ptr.X)
			}
			nextID, ok := nextExpr.(*ast.Ident)
			if !ok {
				return "", nil, false
			}
			cur = nextID.Name
			continue
		}
		st, ok := ast.Unparen(def.Type).(*ast.StructType)
		if !ok {
			return "", nil, false
		}
		return cur, st, true
	}
	return "", nil, false
}

// resolveEmbeds validates embedded structs after every type and custom codec in
// the package has been indexed, failing closed when an embedded type cannot be
// resolved locally, carries a custom codec, or exceeds maxEmbedDepth.
func (p *sourcePackage) resolveEmbeds() {
	const (
		stateUnvisited = 0
		stateVisiting  = 1
		stateOK        = 2
		stateBad       = 3
	)
	state := map[string]int{}
	var check func(name string, depth int) bool
	check = func(name string, depth int) bool {
		if p.problems[name] != "" {
			state[name] = stateBad
			return false
		}
		switch state[name] {
		case stateOK:
			return true
		case stateBad:
			return false
		case stateVisiting:
			return true // Cycle guarded; concrete fields are bounded by BFS visited set.
		}
		def := p.types[name]
		if def == nil {
			return false
		}
		st, ok := ast.Unparen(def.Type).(*ast.StructType)
		if !ok {
			state[name] = stateOK
			return true
		}
		state[name] = stateVisiting
		for _, f := range st.Fields.List {
			if len(f.Names) != 0 {
				continue
			}
			targetName, _, ok := p.embedTarget(f.Type)
			if !ok {
				p.problems[name] = embedProblem
				state[name] = stateBad
				return false
			}
			tag, _ := jsonTag(f)
			keyName, _, _ := strings.Cut(tag, ",")
			explicit := validName(keyName)
			if explicit && !ast.IsExported(embedIdentName(f.Type)) {
				p.problems[name] = embedProblem
				state[name] = stateBad
				return false
			}
			nextDepth := depth
			if tag != "-" && !explicit {
				nextDepth = depth + 1
				if nextDepth > maxEmbedDepth {
					p.problems[name] = embedProblem
					state[name] = stateBad
					return false
				}
			}
			if !check(targetName, nextDepth) {
				p.problems[name] = embedProblem
				state[name] = stateBad
				return false
			}
			if tag != "-" && !explicit && p.tagged[targetName] {
				p.tagged[name] = true
			}
		}
		state[name] = stateOK
		return true
	}

	for _, name := range slices.Sorted(maps.Keys(p.types)) {
		// Check each struct from depth 0 independently so a struct valid at
		// depth 0 doesn't mask a deeper caller exceeding maxEmbedDepth.
		clear(state)
		check(name, 0)
	}
}

// Print without source positions so a file move or reformat of an opaque
// type does not generate an unrelated coverage warning.
func declaration(node ast.Node) string {
	var out strings.Builder
	_ = printer.Fprint(&out, token.NewFileSet(), node)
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
	return p.structFields(name, false)
}

// directOnly is used solely to check for overlap with a separately
// resolved, unchanged imported embedding. Never edit the cached AST.
func (p *sourcePackage) structFields(name string, directOnly bool) message {
	t := p.types[name]
	m := message{
		location: p.location(t.Name), problem: p.problems[name],
		fields: map[string]field{}, folded: map[string]string{}, ignored: map[string]string{},
	}
	if directOnly && m.problem == embedProblem {
		m.problem = ""
	}
	if m.problem != "" {
		return m
	}
	st, ok := ast.Unparen(t.Type).(*ast.StructType)
	if !ok {
		m.problem = "type is not a direct struct declaration"
		return m
	}

	type embedNode struct {
		name string
		st   *ast.StructType
	}
	type candidate struct {
		depth  int
		tagged bool
		order  int
		field  field
	}

	var opaque typeParameters
	if directOnly {
		opaque = parameters(t)
	}
	level := []embedNode{{name: name, st: st}}
	visited := map[string]bool{name: true}
	candidates := map[string][]candidate{}
	ignored := map[string]string{}
	seq := 0

	for depth := 0; len(level) > 0; depth++ {
		nextCount := map[string]int{}
		var nextLevel []embedNode
		for _, node := range level {
			for _, f := range node.st.Fields.List {
				tag, _ := jsonTag(f)
				keyName, opts, _ := strings.Cut(tag, ",")
				explicit := validName(keyName)
				if !explicit {
					keyName = ""
				}
				if len(f.Names) == 0 {
					if directOnly {
						continue
					}
					embedName := embedIdentName(f.Type)
					targetName, targetSt, ok := p.embedTarget(f.Type)
					if !ok {
						m.problem = embedProblem
						return m
					}
					if tag == "-" {
						if ast.IsExported(embedName) && ignored[embedName] == "" {
							ignored[embedName] = p.location(f.Type)
						}
						continue
					}
					if explicit {
						if !ast.IsExported(embedName) {
							m.problem = embedProblem
							return m
						}
						seq++
						candidates[keyName] = append(candidates[keyName], candidate{
							depth: depth, tagged: true, order: seq,
							field: field{name: embedName, key: keyName, shape: "object", location: p.location(f.Type)},
						})
						continue
					}
					if depth+1 > maxEmbedDepth {
						m.problem = embedProblem
						return m
					}
					if visited[targetName] {
						continue
					}
					nextCount[targetName]++
					if nextCount[targetName] == 1 {
						nextLevel = append(nextLevel, embedNode{name: targetName, st: targetSt})
					}
					continue
				}

				shape := p.shape(f.Type, 0)
				limits := p.constraint(f.Type)
				if opaque.usedBy(f.Type) {
					shape, limits = "", constraint{}
				}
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
						if ignored[id.Name] == "" {
							ignored[id.Name] = p.location(id)
						}
						continue
					}
					key := keyName
					if key == "" {
						key = id.Name
					}
					seq++
					candidates[key] = append(candidates[key], candidate{
						depth: depth, tagged: explicit, order: seq,
						field: field{constraint: limits, name: id.Name, key: key, shape: shape, location: p.location(id)},
					})
				}
			}
		}
		for _, next := range nextLevel {
			if nextCount[next.name] > 1 {
				// Diamond embedding reaches the same struct via multiple paths at
				// the same depth; fail closed instead of guessing promoted visibility.
				m.problem = "conflicting JSON keys"
				return m
			}
			visited[next.name] = true
		}
		level = nextLevel
	}

	winners := make([]candidate, 0, len(candidates))
	for _, list := range candidates {
		minDepth := list[0].depth
		var shallow []candidate
		for _, c := range list {
			if c.depth == minDepth {
				shallow = append(shallow, c)
			}
		}
		if len(shallow) == 1 {
			winners = append(winners, shallow[0])
			continue
		}
		var tagged []candidate
		for _, c := range shallow {
			if c.tagged {
				tagged = append(tagged, c)
			}
		}
		if len(tagged) == 1 {
			winners = append(winners, tagged[0])
			continue
		}
		m.problem = "conflicting JSON keys"
		return m
	}

	slices.SortFunc(winners, func(a, b candidate) int {
		return a.order - b.order
	})
	visibleGoNames := make(map[string]bool, len(winners))
	for _, w := range winners {
		m.fields[w.field.key] = w.field
		visibleGoNames[w.field.name] = true
		if folded := foldKey(w.field.key); m.folded[folded] == "" {
			m.folded[folded] = w.field.key
		}
	}
	for goName, loc := range ignored {
		if !visibleGoNames[goName] {
			m.ignored[goName] = loc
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

// A parameter shadows an identically named package type. Its concrete
// encoding depends on instantiation, even for slices (for example []byte).
type typeParameters map[string]bool

func parameters(def *ast.TypeSpec) typeParameters {
	if def.TypeParams == nil {
		return nil
	}
	names := typeParameters{}
	for _, field := range def.TypeParams.List {
		for _, name := range field.Names {
			names[name.Name] = true
		}
	}
	return names
}

func (params typeParameters) usedBy(expr ast.Expr) bool {
	if len(params) == 0 {
		return false
	}
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.SelectorExpr:
			return false
		case *ast.Ident:
			found = found || params[x.Name]
		}
		return !found
	})
	return found
}
