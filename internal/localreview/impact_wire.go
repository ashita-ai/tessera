package localreview

import (
	"cmp"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/gosource"
)

type wireDefHit struct {
	Start, End int
	Kind       string // "wire_type" or "wire_const"
	Ops        []reviewOperation
}

type wireSymKey struct {
	dir  string
	name string
}

type goHandlerOp struct {
	op         reviewOperation
	start, end int
}

type goLineOp struct {
	op   reviewOperation
	line int
}

type goFileOps struct {
	handlers []goHandlerOp
	regs     []goLineOp
	calls    []goLineOp
}

const (
	wireImpactFileLimit  = 1 << 20
	wireImpactTotalLimit = 16 << 20
	wireImpactMaxFiles   = 256
	wireImpactMaxDirs    = 128
)

const (
	wireTypeUnknownNote  = "Matched by static Go struct reference in discovered handler or caller files. Runtime encoding, reflection and unindexed packages are unknown."
	wireConstUnknownNote = "Matched by static Go constant reference in discovered handler or caller files. Dynamic path assembly and unindexed packages are unknown."
)

// indexGoWireDefs traces exported Go struct types and string constants
// referenced by already-discovered Go handlers, registrations, and call sites.
// It inspects only those known Go files and the local packages they import.
func indexGoWireDefs(tree fs.FS, hits map[reviewOperation]*ImpactHit) map[string][]wireDefHit {
	if tree == nil || len(hits) == 0 {
		return nil
	}
	byFile := map[string]*goFileOps{}
	ensure := func(file string) *goFileOps {
		if !isWireImpactGoFile(file) {
			return nil
		}
		if byFile[file] == nil {
			byFile[file] = &goFileOps{}
		}
		return byFile[file]
	}

	for op, hit := range hits {
		for _, reg := range hit.Registrations {
			if file, line := routeLocation(reg.Location); line > 0 {
				if fo := ensure(file); fo != nil {
					fo.regs = append(fo.regs, goLineOp{op: op, line: line})
				}
			}
			if span := reg.Handler; span != nil && span.Start > 0 && span.End >= span.Start {
				if fo := ensure(span.File); fo != nil {
					fo.handlers = append(fo.handlers, goHandlerOp{op: op, start: span.Start, end: span.End})
				}
			}
		}
		for _, call := range hit.Calls {
			if file, line := routeLocation(call.Location); line > 0 {
				if fo := ensure(file); fo != nil {
					fo.calls = append(fo.calls, goLineOp{op: op, line: line})
				}
			}
		}
	}
	if len(byFile) == 0 {
		return nil
	}

	// Collect go.mod manifests along ancestor directories of known Go files.
	modules := gosource.Modules{}
	checkedMod := map[string]bool{}
	remaining := wireImpactTotalLimit
	for file := range byFile {
		for dir := path.Dir(file); ; {
			if checkedMod[dir] {
				break
			}
			checkedMod[dir] = true
			modPath := "go.mod"
			if dir != "." {
				modPath = path.Join(dir, "go.mod")
			}
			if data, ok := readWireImpactFile(tree, modPath, &remaining); ok {
				modules[dir] = gosource.ModuleAt(dir, string(data))
			}
			if dir == "." || dir == "/" {
				break
			}
			dir = path.Dir(dir)
		}
	}

	typeOps := map[wireSymKey][]reviewOperation{}
	constOps := map[wireSymKey][]reviewOperation{}
	addOp := func(dst map[wireSymKey][]reviewOperation, k wireSymKey, op reviewOperation) {
		if !slices.Contains(dst[k], op) {
			dst[k] = append(dst[k], op)
		}
	}

	knownFiles := make([]string, 0, len(byFile))
	for f := range byFile {
		knownFiles = append(knownFiles, f)
	}
	slices.Sort(knownFiles)
	if len(knownFiles) > wireImpactMaxFiles {
		knownFiles = knownFiles[:wireImpactMaxFiles]
	}

	for _, filePath := range knownFiles {
		if remaining <= 0 {
			break
		}
		data, ok := readWireImpactFile(tree, filePath, &remaining)
		if !ok {
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, filePath, data, 0)
		if err != nil {
			continue
		}
		importDirs := map[string]string{}
		for _, imp := range file.Imports {
			if imp.Path == nil {
				continue
			}
			rawPath := strings.Trim(imp.Path.Value, `"`)
			if rawPath == "" {
				continue
			}
			alias := path.Base(rawPath)
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			if alias == "" || alias == "." || alias == "_" {
				continue
			}
			if dir := resolveWireImportDir(tree, modules, filePath, rawPath); dir != "" {
				importDirs[alias] = dir
			}
		}
		scanGoFileWireRefs(set, file, path.Dir(filePath), importDirs, byFile[filePath], func(k wireSymKey, op reviewOperation) {
			addOp(typeOps, k, op)
		}, func(k wireSymKey, op reviewOperation) {
			addOp(constOps, k, op)
		})
	}

	if len(typeOps) == 0 && len(constOps) == 0 {
		return nil
	}

	refDirs := map[string]bool{}
	for k := range typeOps {
		refDirs[k.dir] = true
	}
	for k := range constOps {
		refDirs[k.dir] = true
	}
	sortedDirs := make([]string, 0, len(refDirs))
	for d := range refDirs {
		sortedDirs = append(sortedDirs, d)
	}
	slices.Sort(sortedDirs)
	if len(sortedDirs) > wireImpactMaxDirs {
		sortedDirs = sortedDirs[:wireImpactMaxDirs]
	}

	wireDefs := map[string][]wireDefHit{}
	scannedFiles := 0
	for _, dir := range sortedDirs {
		if remaining <= 0 || scannedFiles >= wireImpactMaxFiles {
			break
		}
		if !wireImpactValidDir(tree, dir) {
			continue
		}
		entries, err := fs.ReadDir(tree, dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if remaining <= 0 || scannedFiles >= wireImpactMaxFiles {
				break
			}
			if !entry.Type().IsRegular() {
				continue
			}
			defFile := entry.Name()
			if dir != "." {
				defFile = path.Join(dir, entry.Name())
			}
			if !isWireImpactGoFile(defFile) {
				continue
			}
			scannedFiles++
			data, ok := readWireImpactFile(tree, defFile, &remaining)
			if !ok {
				continue
			}
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, defFile, data, parser.SkipObjectResolution)
			if err != nil {
				continue
			}
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				switch gen.Tok {
				case token.TYPE:
					for _, spec := range gen.Specs {
						ts, ok := spec.(*ast.TypeSpec)
						if !ok || !ts.Name.IsExported() {
							continue
						}
						if _, isStruct := ast.Unparen(ts.Type).(*ast.StructType); !isStruct {
							continue
						}
						ops := typeOps[wireSymKey{dir: dir, name: ts.Name.Name}]
						if len(ops) == 0 {
							continue
						}
						start := set.PositionFor(ts.Pos(), false).Line
						if len(gen.Specs) == 1 {
							start = min(start, set.PositionFor(gen.TokPos, false).Line)
						}
						end := set.PositionFor(ts.End(), false).Line
						wireDefs[defFile] = append(wireDefs[defFile], wireDefHit{
							Start: start,
							End:   end,
							Kind:  "wire_type",
							Ops:   sortReviewOps(ops),
						})
					}
				case token.CONST:
					for _, spec := range gen.Specs {
						vs, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for idx, id := range vs.Names {
							if !id.IsExported() || !isGoStringConst(vs, idx) {
								continue
							}
							ops := constOps[wireSymKey{dir: dir, name: id.Name}]
							if len(ops) == 0 {
								continue
							}
							start := set.PositionFor(id.Pos(), false).Line
							if len(gen.Specs) == 1 && len(vs.Names) == 1 {
								start = min(start, set.PositionFor(gen.TokPos, false).Line)
							}
							end := set.PositionFor(vs.End(), false).Line
							wireDefs[defFile] = append(wireDefs[defFile], wireDefHit{
								Start: start,
								End:   end,
								Kind:  "wire_const",
								Ops:   sortReviewOps(ops),
							})
						}
					}
				}
			}
		}
	}
	if len(wireDefs) == 0 {
		return nil
	}
	return wireDefs
}

func scanGoFileWireRefs(
	set *token.FileSet,
	file *ast.File,
	fileDir string,
	importDirs map[string]string,
	fo *goFileOps,
	addTypeOp func(wireSymKey, reviewOperation),
	addConstOp func(wireSymKey, reviewOperation),
) {
	type funcInfo struct {
		decl       *ast.FuncDecl
		name       string
		start, end int
		callOps    []reviewOperation // distinct ops called inside this function
		handlerOps []reviewOperation // distinct ops handled by this function
		calledBy   []*funcInfo       // reverse 1-hop same-file call edges
		refs       []wireSymKey      // symbols referenced anywhere in this function
	}

	var funcs []*funcInfo
	funcsByName := map[string]*funcInfo{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		fi := &funcInfo{
			decl:  fn,
			start: set.PositionFor(fn.Pos(), false).Line,
			end:   set.PositionFor(fn.End(), false).Line,
		}
		if fn.Recv == nil {
			fi.name = fn.Name.Name
			funcsByName[fi.name] = fi
		}
		for _, h := range fo.handlers {
			if h.start <= fi.end && h.end >= fi.start {
				if !slices.Contains(fi.handlerOps, h.op) {
					fi.handlerOps = append(fi.handlerOps, h.op)
				}
			}
		}
		for _, c := range fo.calls {
			if c.line >= fi.start && c.line <= fi.end {
				if !slices.Contains(fi.callOps, c.op) {
					fi.callOps = append(fi.callOps, c.op)
				}
			}
		}
		funcs = append(funcs, fi)
	}

	// Build 1-hop same-file call graph so a handler/client calling a local decode helper propagates.
	for _, fi := range funcs {
		ast.Inspect(fi.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok {
				if callee := funcsByName[id.Name]; callee != nil && callee != fi {
					if !slices.Contains(callee.calledBy, fi) {
						callee.calledBy = append(callee.calledBy, fi)
					}
				}
			}
			return true
		})
	}

	// Map registration lines and call lines to their enclosing CallExpr line ranges.
	type lineSpanOp struct {
		op         reviewOperation
		start, end int
	}
	var regSpans []lineSpanOp
	var callSpans []lineSpanOp
	regLineSet := map[int][]reviewOperation{}
	for _, r := range fo.regs {
		regLineSet[r.line] = append(regLineSet[r.line], r.op)
	}
	callLineSet := map[int][]reviewOperation{}
	for _, c := range fo.calls {
		callLineSet[c.line] = append(callLineSet[c.line], c.op)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		startLine := set.PositionFor(call.Pos(), false).Line
		endLine := set.PositionFor(call.End(), false).Line
		if ops := regLineSet[startLine]; len(ops) > 0 {
			for _, op := range ops {
				regSpans = append(regSpans, lineSpanOp{op: op, start: startLine, end: endLine})
			}
		}
		if ops := callLineSet[startLine]; len(ops) > 0 {
			for _, op := range ops {
				callSpans = append(callSpans, lineSpanOp{op: op, start: startLine, end: endLine})
			}
		}
		return true
	})

	recordRef := func(k wireSymKey, line int, enclosing *funcInfo) {
		// Exact registration CallExpr span (handles shared registerRoutes without cross-talk).
		for _, rs := range regSpans {
			if line >= rs.start && line <= rs.end {
				addTypeOp(k, rs.op)
				addConstOp(k, rs.op)
			}
		}
		// Exact caller CallExpr span.
		for _, cs := range callSpans {
			if line >= cs.start && line <= cs.end {
				addTypeOp(k, cs.op)
				addConstOp(k, cs.op)
			}
		}
		// Direct handler span.
		for _, h := range fo.handlers {
			if line >= h.start && line <= h.end {
				addTypeOp(k, h.op)
				addConstOp(k, h.op)
			}
		}
		if enclosing == nil {
			return
		}
		if !slices.Contains(enclosing.refs, k) {
			enclosing.refs = append(enclosing.refs, k)
		}
		// Type references anywhere inside a client function apply to calls in that function.
		for _, op := range enclosing.callOps {
			addTypeOp(k, op)
		}
		// Const references inside a single-operation client function (e.g. `u := base + wire.OrdersPath; http.Get(u)`).
		if len(enclosing.callOps) == 1 {
			addConstOp(k, enclosing.callOps[0])
		}
		// 1-hop same-file helper called by a handler or client function.
		for _, caller := range enclosing.calledBy {
			for _, op := range caller.handlerOps {
				addTypeOp(k, op)
			}
			for _, op := range caller.callOps {
				addTypeOp(k, op)
			}
		}
	}

	inspectNode := func(root ast.Node, enclosing *funcInfo) {
		skipIdent := map[*ast.Ident]bool{}
		ast.Inspect(root, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				skipIdent[x.Sel] = true
				if id, ok := x.X.(*ast.Ident); ok && id.Obj == nil {
					if dir := importDirs[id.Name]; dir != "" && x.Sel.IsExported() {
						recordRef(wireSymKey{dir: dir, name: x.Sel.Name}, set.PositionFor(x.Sel.Pos(), false).Line, enclosing)
					}
				}
			case *ast.KeyValueExpr:
				if id, ok := x.Key.(*ast.Ident); ok {
					skipIdent[id] = true
				}
			case *ast.Field:
				for _, id := range x.Names {
					skipIdent[id] = true
				}
			case *ast.TypeSpec:
				skipIdent[x.Name] = true
			case *ast.ValueSpec:
				for _, id := range x.Names {
					skipIdent[id] = true
				}
			case *ast.FuncDecl:
				skipIdent[x.Name] = true
			case *ast.Ident:
				if skipIdent[x] || !x.IsExported() {
					return true
				}
				if x.Obj == nil || x.Obj.Kind == ast.Typ || x.Obj.Kind == ast.Con {
					recordRef(wireSymKey{dir: fileDir, name: x.Name}, set.PositionFor(x.Pos(), false).Line, enclosing)
				}
			}
			return true
		})
	}

	for _, fi := range funcs {
		inspectNode(fi.decl, fi)
	}
}

func resolveWireImportDir(tree fs.FS, modules gosource.Modules, fromFile, importPath string) string {
	if dir := modules.Resolve(fromFile, importPath); dir != "" {
		if wireImpactValidDir(tree, dir) {
			return dir
		}
		return ""
	}
	// Fallback when no go.mod exists: match an unambiguous local suffix directory.
	parts := strings.Split(importPath, "/")
	for i := 1; i < len(parts); i++ {
		cand := path.Clean(strings.Join(parts[i:], "/"))
		if cand != "." && cand != "" && !strings.HasPrefix(cand, "..") && wireImpactValidDir(tree, cand) {
			return cand
		}
	}
	return ""
}

func isWireImpactGoFile(name string) bool {
	if !validImpactFile(name) || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, ".pb.go") {
		return false
	}
	base := path.Base(name)
	return base[0] != '.' && base[0] != '_'
}

func wireImpactValidDir(tree fs.FS, dir string) bool {
	if dir == "." {
		return true
	}
	if !fs.ValidPath(dir) {
		return false
	}
	if links, ok := tree.(fs.ReadLinkFS); ok {
		var parent string
		for part := range strings.SplitSeq(dir, "/") {
			parent = path.Join(parent, part)
			info, err := links.Lstat(parent)
			if err != nil || !info.IsDir() {
				return false
			}
		}
		return true
	}
	info, err := fs.Stat(tree, dir)
	return err == nil && info.IsDir()
}

func readWireImpactFile(tree fs.FS, name string, remaining *int) ([]byte, bool) {
	if *remaining <= 0 || !fs.ValidPath(name) {
		return nil, false
	}
	if links, ok := tree.(fs.ReadLinkFS); ok {
		for i := 0; i < len(name); i++ {
			if name[i] == '/' {
				info, err := links.Lstat(name[:i])
				if err != nil || !info.IsDir() {
					return nil, false
				}
			}
		}
		info, err := links.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			return nil, false
		}
	}
	f, err := tree.Open(name)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	limit := min(*remaining, wireImpactFileLimit)
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(data) > limit {
		return nil, false
	}
	*remaining -= len(data)
	return data, true
}

func isGoStringConst(vs *ast.ValueSpec, idx int) bool {
	if vs.Type != nil {
		if id, ok := ast.Unparen(vs.Type).(*ast.Ident); ok && id.Name == "string" {
			return true
		}
	}
	if idx >= len(vs.Values) {
		return false
	}
	return isGoStringExpr(vs.Values[idx], 0)
}

func isGoStringExpr(expr ast.Expr, depth int) bool {
	if expr == nil || depth > 8 {
		return false
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		return e.Kind == token.STRING
	case *ast.BinaryExpr:
		return e.Op == token.ADD && (isGoStringExpr(e.X, depth+1) || isGoStringExpr(e.Y, depth+1))
	}
	return false
}

func sortReviewOps(ops []reviewOperation) []reviewOperation {
	out := slices.Clone(ops)
	slices.SortFunc(out, func(a, b reviewOperation) int {
		return cmp.Or(strings.Compare(a.service, b.service), strings.Compare(a.key, b.key))
	})
	return slices.Compact(out)
}
