package localreview

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/gosource"
	"github.com/ashita-ai/tessera/internal/wire"
	"github.com/ashita-ai/tessera/internal/wireuse"
)

type wireDefHit struct {
	Type       string
	Start, End int
	Kind       string // "wire_type", "wire_codec" "wire_result" or "wire_const"
	Ops        []reviewOperation
	responses  map[reviewOperation]*HTTPResultTrace
	decodes    map[reviewOperation]*wireuse.HandlerDecode
}

type wireSymKey struct {
	dir      string
	name     string
	response *HTTPResultTrace
	decode   *wireuse.HandlerDecode
	helper   *wireuse.HandlerCall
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
	wireImpactFileLimit     = 1 << 20
	wireImpactTotalLimit    = 64 << 20
	wireImpactMaxKnownFiles = 2048
	wireImpactMaxDirFiles   = 512
	wireImpactMaxDirs       = 1024
	wireTransitiveMaxDepth  = 3
)

const (
	wireCodecUnknownNote = "An operation references the Go receiver type. Confirm this method runs for the actual payload and build variant."
	wireTypeUnknownNote  = "Matched by static Go struct reference in discovered handler or caller files. Runtime encoding, reflection and unindexed packages are unknown."
	wireConstUnknownNote = "Matched by static Go constant reference in discovered handler or caller files. Dynamic path assembly and unindexed packages are unknown."
)

// indexGoWireDefs traces exported Go struct types and string constants
// referenced by already-discovered Go handlers, registrations, and call sites.
// It inspects only those known Go files and the local packages they import,
// avoiding cross-package file-budget starvation and propagating through
// same-package struct fields up to wireTransitiveMaxDepth hops.
func indexGoWireDefs(tree fs.FS, hits map[reviewOperation]*ImpactHit) (map[string][]wireDefHit, bool) {
	if tree == nil || len(hits) == 0 {
		return nil, false
	}
	byFile := collectGoFileOps(hits)
	if len(byFile) == 0 {
		return nil, false
	}

	remaining := wireImpactTotalLimit
	modules := collectWireModules(tree, byFile, "", &remaining)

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
	truncated := false
	if len(knownFiles) > wireImpactMaxKnownFiles {
		knownFiles = knownFiles[:wireImpactMaxKnownFiles]
		truncated = true
	}

	for _, filePath := range knownFiles {
		if remaining <= 0 {
			truncated = true
			break
		}
		scanKnownWireFile(tree, modules, filePath, byFile[filePath], &remaining, func(k wireSymKey, op reviewOperation) {
			addOp(typeOps, k, op)
		}, func(k wireSymKey, op reviewOperation) {
			addOp(constOps, k, op)
		})
	}

	if len(typeOps) == 0 && len(constOps) == 0 {
		return nil, truncated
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
		truncated = true
	}

	wireDefs := map[string][]wireDefHit{}
	for _, dir := range sortedDirs {
		if remaining <= 0 {
			truncated = true
			break
		}
		scanWireDefDir(tree, dir, typeOps, constOps, &remaining, wireDefs, false)
	}
	if len(wireDefs) == 0 {
		return nil, truncated
	}
	return wireDefs, truncated
}

// indexGoWireDefsForFile resolves Go wire definitions specifically for targetFile.
// It prioritizes all files in targetFile's own package directory first, and uses
// a fast import-block pre-filter over known handler/caller files so unrelated
// packages never starve cross-package or cross-module resolution.
func indexGoWireDefsForFile(tree fs.FS, hits map[reviewOperation]*ImpactHit, targetFile string) map[string][]wireDefHit {
	if tree == nil || len(hits) == 0 || !isWireImpactGoFile(targetFile) {
		return nil
	}
	byFile := collectGoFileOps(hits)
	if len(byFile) == 0 {
		return nil
	}
	targetDir := path.Dir(targetFile)
	remaining := wireImpactTotalLimit
	modules := collectWireModules(tree, byFile, targetFile, &remaining)
	targetImportPath := wireTargetImportPath(modules, targetDir)
	targetPkgName := readWirePackageName(tree, targetFile, &remaining)
	targetDirBase := path.Base(targetDir)
	if targetDir == "." {
		targetDirBase = ""
	}

	// Partition known files: same-package files FIRST (no starvation), then cross-package files.
	var sameDirFiles []string
	var otherFiles []string
	for f := range byFile {
		if path.Dir(f) == targetDir {
			sameDirFiles = append(sameDirFiles, f)
		} else {
			otherFiles = append(otherFiles, f)
		}
	}
	slices.Sort(sameDirFiles)
	slices.Sort(otherFiles)

	typeOps := map[wireSymKey][]reviewOperation{}
	constOps := map[wireSymKey][]reviewOperation{}
	addOp := func(dst map[wireSymKey][]reviewOperation, k wireSymKey, op reviewOperation) {
		if k.dir != targetDir {
			return
		}
		if !slices.Contains(dst[k], op) {
			dst[k] = append(dst[k], op)
		}
	}

	// 1. Always parse ALL known files in targetFile's own package directory first.
	for _, filePath := range sameDirFiles {
		if remaining <= 0 {
			break
		}
		scanKnownWireFile(tree, modules, filePath, byFile[filePath], &remaining, func(k wireSymKey, op reviewOperation) {
			addOp(typeOps, k, op)
		}, func(k wireSymKey, op reviewOperation) {
			addOp(constOps, k, op)
		})
	}

	// 2. Fast-path import scan over cross-package files: only full-parse files
	// whose import block actually resolves to targetDir.
	for _, filePath := range otherFiles {
		if remaining <= 0 {
			break
		}
		data, ok := readWireImpactFile(tree, filePath, &remaining)
		if !ok {
			continue
		}
		if !mayImportWireTarget(data, targetImportPath, targetDir, targetDirBase, targetPkgName) {
			continue
		}
		if !fileImportsWireDir(tree, modules, filePath, data, targetDir) {
			continue
		}
		scanKnownWireFileData(tree, modules, filePath, data, byFile[filePath], func(k wireSymKey, op reviewOperation) {
			addOp(typeOps, k, op)
		}, func(k wireSymKey, op reviewOperation) {
			addOp(constOps, k, op)
		})
	}

	if len(typeOps) == 0 && len(constOps) == 0 {
		return nil
	}

	wireDefs := map[string][]wireDefHit{}
	scanWireDefDir(tree, targetDir, typeOps, constOps, &remaining, wireDefs, true)
	if len(wireDefs) == 0 {
		return nil
	}
	return wireDefs
}

func collectGoFileOps(hits map[reviewOperation]*ImpactHit) map[string]*goFileOps {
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
	return byFile
}

func collectWireModules(tree fs.FS, byFile map[string]*goFileOps, extraFile string, remaining *int) gosource.Modules {
	modules := gosource.Modules{}
	checkedMod := map[string]bool{}
	collectAncestors := func(file string) {
		if file == "" {
			return
		}
		for dir := path.Dir(file); ; {
			if checkedMod[dir] {
				break
			}
			checkedMod[dir] = true
			modPath := "go.mod"
			if dir != "." {
				modPath = path.Join(dir, "go.mod")
			}
			if data, ok := readWireImpactFile(tree, modPath, remaining); ok {
				modules[dir] = gosource.ModuleAt(dir, string(data))
			}
			if dir == "." || dir == "/" {
				break
			}
			dir = path.Dir(dir)
		}
	}
	collectAncestors(extraFile)
	for file := range byFile {
		collectAncestors(file)
	}
	return modules
}

func wireTargetImportPath(modules gosource.Modules, targetDir string) string {
	bestDir := ""
	bestMod := ""
	for modDir, mod := range modules {
		if mod.Name == "" {
			continue
		}
		if modDir == "." || targetDir == modDir || strings.HasPrefix(targetDir, modDir+"/") {
			if bestMod == "" || len(modDir) > len(bestDir) {
				bestDir = modDir
				bestMod = mod.Name
			}
		}
	}
	if bestMod == "" {
		return ""
	}
	if targetDir == bestDir {
		return bestMod
	}
	rel := targetDir
	if bestDir != "." {
		rel = strings.TrimPrefix(targetDir, bestDir+"/")
	}
	if rel == "" || rel == "." {
		return bestMod
	}
	return bestMod + "/" + rel
}

func readWirePackageName(tree fs.FS, filePath string, remaining *int) string {
	data, ok := readWireImpactFile(tree, filePath, remaining)
	if !ok {
		return ""
	}
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, filePath, data, parser.PackageClauseOnly)
	if err != nil || file == nil || file.Name == nil {
		return ""
	}
	return file.Name.Name
}

func mayImportWireTarget(data []byte, targetImportPath, targetDir, targetDirBase, targetPkgName string) bool {
	if !bytes.Contains(data, []byte("import")) {
		return false
	}
	if targetImportPath != "" && bytes.Contains(data, []byte(targetImportPath)) {
		return true
	}
	if targetDir != "" && targetDir != "." && bytes.Contains(data, []byte(targetDir)) {
		return true
	}
	if targetDirBase != "" && bytes.Contains(data, []byte("/"+targetDirBase+`"`)) {
		return true
	}
	if targetPkgName != "" && bytes.Contains(data, []byte("/"+targetPkgName+`"`)) {
		return true
	}
	return false
}

func fileImportsWireDir(tree fs.FS, modules gosource.Modules, filePath string, data []byte, targetDir string) bool {
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, filePath, data, parser.ImportsOnly)
	if err != nil || file == nil {
		return false
	}
	for _, imp := range file.Imports {
		if imp.Path == nil {
			continue
		}
		rawPath := strings.Trim(imp.Path.Value, `"`)
		if rawPath == "" {
			continue
		}
		if resolveWireImportDir(tree, modules, filePath, rawPath) == targetDir {
			return true
		}
	}
	return false
}

func scanKnownWireFile(
	tree fs.FS,
	modules gosource.Modules,
	filePath string,
	fo *goFileOps,
	remaining *int,
	addTypeOp func(wireSymKey, reviewOperation),
	addConstOp func(wireSymKey, reviewOperation),
) {
	data, ok := readWireImpactFile(tree, filePath, remaining)
	if !ok {
		return
	}
	scanKnownWireFileData(tree, modules, filePath, data, fo, addTypeOp, addConstOp)
}

func scanKnownWireFileData(
	tree fs.FS,
	modules gosource.Modules,
	filePath string,
	data []byte,
	fo *goFileOps,
	addTypeOp func(wireSymKey, reviewOperation),
	addConstOp func(wireSymKey, reviewOperation),
) {
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, filePath, data, 0)
	if err != nil {
		return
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
	if len(fo.handlers) > 0 && bytes.Contains(data, []byte("NewDecoder")) {
		for _, dec := range wireuse.HandlerDecodes(set, file) {
			for _, h := range fo.handlers {
				if h.start <= dec.Line && dec.Line <= h.end {
					addTypeOp(wireSymKey{dir: path.Dir(filePath), name: dec.Type, decode: &dec}, h.op)
				}
			}
		}
	}
	if len(fo.handlers) > 0 && bytes.Contains(data, []byte("net/http")) {
		for _, c := range wireuse.HandlerCalls(set, file) {
			for _, h := range fo.handlers {
				if h.start <= c.Line && c.Line <= h.end {
					addTypeOp(wireSymKey{dir: path.Dir(filePath), name: c.Name, helper: &c}, h.op)
				}
			}
		}
	}
	scanResponseResults(set, file, importDirs, fo.handlers, addTypeOp)
	scanGoFileWireRefs(set, file, path.Dir(filePath), importDirs, fo, addTypeOp, addConstOp)
}

type wireStructDef struct {
	pkg        string
	file       string
	name       string
	start      int
	end        int
	structDef  bool
	fieldTypes []string
}

type wireNamedSpan struct {
	file  string
	name  string
	start int
	end   int
}

// scanWireDefDir scans a single package directory for matching structs
// and string constants, propagating operations transitively across same-package
// struct fields up to wireTransitiveMaxDepth hops.
func scanWireDefDir(
	tree fs.FS,
	dir string,
	typeOps map[wireSymKey][]reviewOperation,
	constOps map[wireSymKey][]reviewOperation,
	remaining *int,
	wireDefs map[string][]wireDefHit,
	unboundedDir bool,
) {
	if !wireImpactValidDir(tree, dir) {
		return
	}
	entries, err := fs.ReadDir(tree, dir)
	if err != nil {
		return
	}

	// Collect initial needed type and const names for this directory.
	results := map[string]map[reviewOperation]*HTTPResultTrace{}
	decodes := map[string]map[reviewOperation]*wireuse.HandlerDecode{}
	recordDecode := func(dec *wireuse.HandlerDecode, ops []reviewOperation) {
		if decodes[dec.Type] == nil {
			decodes[dec.Type] = map[reviewOperation]*wireuse.HandlerDecode{}
		}
		for _, op := range ops {
			if earlierDecode(dec, decodes[dec.Type][op]) {
				decodes[dec.Type][op] = dec
			}
		}
	}
	helperNames := map[string]bool{}
	helperTargets := map[string]bool{}
	var helpers wireuse.HandlerHelpers
	dirTypeOps := map[string][]reviewOperation{}
	for k, ops := range typeOps {
		if k.dir == dir && len(ops) > 0 {
			if k.helper != nil {
				helperNames[k.name] = true
				helperTargets[k.helper.Target] = true
			} else if k.decode != nil {
				recordDecode(k.decode, ops)
			} else if k.response != nil {
				for _, op := range ops {
					saveResponse(results, k.name, op, k.response)
				}
			} else {
				dirTypeOps[k.name] = slices.Clone(ops)
			}
		}
	}
	dirConstOps := map[string][]reviewOperation{}
	for k, ops := range constOps {
		if k.dir == dir && len(ops) > 0 {
			dirConstOps[k.name] = slices.Clone(ops)
		}
	}
	if len(helperNames) == 0 && len(decodes) == 0 && len(results) == 0 && len(dirTypeOps) == 0 && len(dirConstOps) == 0 {
		return
	}

	var goFiles []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		defFile := entry.Name()
		if dir != "." {
			defFile = path.Join(dir, entry.Name())
		}
		if isWireImpactGoFile(defFile) {
			goFiles = append(goFiles, defFile)
		}
	}
	if len(goFiles) == 0 {
		return
	}

	// Lazy file cache so we only read bytes when needed and only AST-parse files
	// whose bytes actually mention at least one symbol in our active frontier.
	fileBytes := map[string][]byte{}
	parsed := map[string]bool{}
	typeDefsByName := map[string][]wireStructDef{}
	var constDefs []wireNamedSpan
	type methodKey struct{ receiver, method string }
	methods := map[methodKey]wireNamedSpan{}
	returns := map[string]wireNamedSpan{}
	resultIndexComplete := true
	parsedCount := 0

	readOnce := func(defFile string) ([]byte, bool) {
		if data, ok := fileBytes[defFile]; ok {
			return data, data != nil
		}
		data, ok := readWireImpactFile(tree, defFile, remaining)
		if !ok {
			fileBytes[defFile] = nil
			return nil, false
		}
		fileBytes[defFile] = data
		return data, true
	}

	parseDefFile := func(defFile string, data []byte) {
		if parsed[defFile] {
			return
		}
		parsed[defFile] = true
		parsedCount++
		set := token.NewFileSet()
		mode := parser.SkipObjectResolution
		if len(helperNames) > 0 && bytes.Contains(data, []byte("func")) && mentionsWireSymbol(data, helperNames) {
			mode = 0
		}
		file, err := parser.ParseFile(set, defFile, data, mode)
		if err != nil {
			resultIndexComplete = false
			return
		}
		if mode == 0 {
			helpers.Add(set, file)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if fn.Recv == nil && results[fn.Name.Name] != nil {
					span := wireNamedSpan{file: defFile, name: firstWireResult(fn), start: set.PositionFor(fn.Pos(), false).Line, end: set.PositionFor(fn.Type.End(), false).Line}
					if _, dup := returns[fn.Name.Name]; dup {
						span = wireNamedSpan{}
					}
					returns[fn.Name.Name] = span
				}
				if receiver := wire.CodecReceiver(fn); ast.IsExported(receiver) {
					key := methodKey{receiver, fn.Name.Name}
					if _, dup := methods[key]; dup {
						methods[key] = wireNamedSpan{}
					} else {
						methods[key] = wireNamedSpan{file: defFile, start: set.PositionFor(fn.Pos(), false).Line, end: set.PositionFor(fn.End(), false).Line}
					}
				}
				continue
			}
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			switch gen.Tok {
			case token.TYPE:
				for _, spec := range gen.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || (!ts.Name.IsExported() && decodes[ts.Name.Name] == nil && !helperTargets[ts.Name.Name]) {
						continue
					}
					_, isStruct := ast.Unparen(ts.Type).(*ast.StructType)
					typeParams := map[string]bool{}
					if ts.TypeParams != nil {
						for _, fl := range ts.TypeParams.List {
							for _, id := range fl.Names {
								typeParams[id.Name] = true
							}
						}
					}
					var fieldTypes []string
					seenField := map[string]bool{}
					collectSamePkgFieldTypes(ts.Type, typeParams, func(name string) {
						if name != ts.Name.Name && !seenField[name] {
							seenField[name] = true
							fieldTypes = append(fieldTypes, name)
						}
					})
					start := set.PositionFor(ts.Pos(), false).Line
					if len(gen.Specs) == 1 {
						start = min(start, set.PositionFor(gen.TokPos, false).Line)
					}
					end := set.PositionFor(ts.End(), false).Line
					typeDefsByName[ts.Name.Name] = append(typeDefsByName[ts.Name.Name], wireStructDef{
						pkg:        file.Name.Name,
						file:       defFile,
						name:       ts.Name.Name,
						start:      start,
						end:        end,
						structDef:  isStruct,
						fieldTypes: fieldTypes,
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
						start := set.PositionFor(id.Pos(), false).Line
						if len(gen.Specs) == 1 && len(vs.Names) == 1 {
							start = min(start, set.PositionFor(gen.TokPos, false).Line)
						}
						end := set.PositionFor(vs.End(), false).Line
						constDefs = append(constDefs, wireNamedSpan{
							file:  defFile,
							name:  id.Name,
							start: start,
							end:   end,
						})
					}
				}
			}
		}
	}

	parseMatchingFiles := func(matches func([]byte) bool) {
		for _, f := range goFiles {
			if parsed[f] {
				continue
			}
			if !unboundedDir && parsedCount >= wireImpactMaxDirFiles {
				resultIndexComplete = false
				break
			}
			data, ok := readOnce(f)
			if !ok {
				resultIndexComplete = false
				continue
			}
			if matches(data) {
				parseDefFile(f, data)
			}
		}
	}

	// Resolve function signatures before expanding the type frontier. A
	// second build variant could give the same function a different result.
	responses := map[string]map[reviewOperation]*HTTPResultTrace{}
	if len(results) > 0 {
		parseMatchingFiles(func(data []byte) bool {
			return bytes.Contains(data, []byte("func")) && mentionsWireSymbol(data, results)
		})
		types := map[string]bool{}
		for _, span := range returns {
			if span.name != "" {
				types[span.name] = true
			}
		}
		if len(types) > 0 {
			parseMatchingFiles(func(data []byte) bool { return bytes.Contains(data, []byte("type")) && mentionsWireSymbol(data, types) })
		}
		if resultIndexComplete {
			for name, span := range returns {
				defs := typeDefsByName[span.name]
				if span.name == "" || len(defs) != 1 || !defs[0].structDef {
					continue
				}
				var ops []reviewOperation
				for op, t := range results[name] {
					ops = append(ops, op)
					trace := *t
					trace.Result = fmt.Sprintf("%s:%d", span.file, span.start)
					results[name][op] = &trace
					saveResponse(responses, span.name, op, &trace)
					if !slices.Contains(dirTypeOps[span.name], op) {
						dirTypeOps[span.name] = append(dirTypeOps[span.name], op)
					}
				}
				wireDefs[span.file] = append(wireDefs[span.file], wireDefHit{
					Start: span.start, End: span.end, Kind: "wire_result",
					Ops: sortReviewOps(ops), responses: results[name],
				})
			}
		}
	}

	if len(helperNames) > 0 {
		parseMatchingFiles(func(data []byte) bool {
			return bytes.Contains(data, []byte("func")) && mentionsWireSymbol(data, helperNames)
		})
		if resultIndexComplete {
			for k, ops := range typeOps {
				if k.dir == dir && k.helper != nil {
					if dec := helpers.Resolve(*k.helper); dec != nil {
						recordDecode(dec, ops)
					}
				}
			}
		}
	}

	// Private types can only enter from a decoder with request input.
	// Resolve the whole declaration before using its name, including
	// competing definitions in files for other build targets.
	if len(decodes) > 0 {
		parseMatchingFiles(func(data []byte) bool {
			return bytes.Contains(data, []byte("type")) && mentionsWireSymbol(data, decodes)
		})
		for name, traces := range decodes {
			defs := typeDefsByName[name]
			if !resultIndexComplete || len(defs) != 1 || !defs[0].structDef {
				delete(decodes, name)
				continue
			}
			for op, trace := range traces {
				if defs[0].pkg != trace.Package {
					delete(traces, op)
					continue
				}
				if !slices.Contains(dirTypeOps[name], op) {
					dirTypeOps[name] = append(dirTypeOps[name], op)
				}
			}
		}
	}

	// Bounded transitive same-package struct-field propagation (depth 0..wireTransitiveMaxDepth).
	frontier := map[string]bool{}
	for name := range dirTypeOps {
		frontier[name] = true
	}
	for depth := 0; depth <= wireTransitiveMaxDepth; depth++ {
		if len(frontier) > 0 || depth == 0 && len(dirConstOps) > 0 {
			parseMatchingFiles(func(data []byte) bool {
				if depth == 0 && len(dirConstOps) > 0 && bytes.Contains(data, []byte("const")) && mentionsWireSymbol(data, dirConstOps) {
					return true
				}
				return len(frontier) > 0 && (bytes.Contains(data, []byte("type")) || bytes.Contains(data, []byte("Marshal")) || bytes.Contains(data, []byte("Unmarshal"))) && mentionsWireSymbol(data, frontier)
			})
		}
		if depth == wireTransitiveMaxDepth || len(frontier) == 0 {
			break
		}
		nextFrontier := map[string]bool{}
		for typeName := range frontier {
			parentOps := dirTypeOps[typeName]
			if len(parentOps) == 0 {
				continue
			}
			for _, def := range typeDefsByName[typeName] {
				for _, fieldType := range def.fieldTypes {
					prevLen := len(dirTypeOps[fieldType])
					for _, op := range parentOps {
						if !slices.Contains(dirTypeOps[fieldType], op) {
							dirTypeOps[fieldType] = append(dirTypeOps[fieldType], op)
						}
					}
					if len(dirTypeOps[fieldType]) > prevLen {
						nextFrontier[fieldType] = true
					}
				}
			}
		}
		frontier = nextFrontier
	}

	// Emit wire_type hits for all matched structs (direct + transitively reached).
	for typeName, ops := range dirTypeOps {
		if len(ops) == 0 {
			continue
		}
		sorted := sortReviewOps(ops)
		for _, def := range typeDefsByName[typeName] {
			if !def.structDef {
				continue
			}
			wireDefs[def.file] = append(wireDefs[def.file], wireDefHit{
				Start: def.start,
				End:   def.end,
				Kind:  "wire_type", Type: typeName, responses: responses[typeName], decodes: decodes[typeName],
				Ops: sorted,
			})
		}
	}

	// A method alone cannot establish the receiver type or choose a build
	// variant. Require one known struct and an unambiguous direct method.
	for key, method := range methods {
		defs, ops := typeDefsByName[key.receiver], dirTypeOps[key.receiver]
		if method.file != "" && len(defs) == 1 && defs[0].structDef && len(ops) > 0 {
			wireDefs[method.file] = append(wireDefs[method.file], wireDefHit{Start: method.start, End: method.end, Kind: "wire_codec", Ops: sortReviewOps(ops)})
		}
	}

	// Emit wire_const hits for all matched exported string constants.
	for _, def := range constDefs {
		ops := dirConstOps[def.name]
		if len(ops) == 0 {
			continue
		}
		wireDefs[def.file] = append(wireDefs[def.file], wireDefHit{
			Start: def.start,
			End:   def.end,
			Kind:  "wire_const",
			Ops:   sortReviewOps(ops),
		})
	}
}

func collectSamePkgFieldTypes(expr ast.Expr, typeParams map[string]bool, emit func(string)) {
	if expr == nil {
		return
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if e.IsExported() && !typeParams[e.Name] {
			emit(e.Name)
		}
	case *ast.StarExpr:
		collectSamePkgFieldTypes(e.X, typeParams, emit)
	case *ast.ArrayType:
		collectSamePkgFieldTypes(e.Elt, typeParams, emit)
	case *ast.MapType:
		collectSamePkgFieldTypes(e.Key, typeParams, emit)
		collectSamePkgFieldTypes(e.Value, typeParams, emit)
	case *ast.IndexExpr:
		collectSamePkgFieldTypes(e.X, typeParams, emit)
		collectSamePkgFieldTypes(e.Index, typeParams, emit)
	case *ast.IndexListExpr:
		collectSamePkgFieldTypes(e.X, typeParams, emit)
		for _, idx := range e.Indices {
			collectSamePkgFieldTypes(idx, typeParams, emit)
		}
	case *ast.StructType:
		if e.Fields == nil {
			return
		}
		for _, f := range e.Fields.List {
			collectSamePkgFieldTypes(f.Type, typeParams, emit)
		}
	case *ast.SelectorExpr:
		// Cross-package type reference; same-package propagation does not cross packages.
		return
	}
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
		lparenLine := set.PositionFor(call.Lparen, false).Line
		selLine := 0
		fun := call.Fun
		for {
			switch f := ast.Unparen(fun).(type) {
			case *ast.IndexExpr:
				fun = f.X
				continue
			case *ast.IndexListExpr:
				fun = f.X
				continue
			}
			break
		}
		if sel, ok := ast.Unparen(fun).(*ast.SelectorExpr); ok {
			selLine = set.PositionFor(sel.Sel.Pos(), false).Line
		}
		matchLines := func(lineSet map[int][]reviewOperation, dst *[]lineSpanOp) {
			seen := map[reviewOperation]bool{}
			for _, l := range []int{startLine, selLine, lparenLine} {
				if l <= 0 {
					continue
				}
				for _, op := range lineSet[l] {
					if !seen[op] {
						seen[op] = true
						*dst = append(*dst, lineSpanOp{op: op, start: startLine, end: endLine})
					}
				}
			}
		}
		matchLines(regLineSet, &regSpans)
		matchLines(callLineSet, &callSpans)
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

	collectExprWireSyms := func(expr ast.Expr) []wireSymKey {
		var syms []wireSymKey
		skip := map[*ast.Ident]bool{}
		ast.Inspect(expr, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				skip[x.Sel] = true
				if id, ok := x.X.(*ast.Ident); ok && id.Obj == nil {
					if dir := importDirs[id.Name]; dir != "" && x.Sel.IsExported() {
						k := wireSymKey{dir: dir, name: x.Sel.Name}
						if !slices.Contains(syms, k) {
							syms = append(syms, k)
						}
					}
				}
			case *ast.Ident:
				if skip[x] || !x.IsExported() {
					return true
				}
				if x.Obj == nil || x.Obj.Kind == ast.Typ || x.Obj.Kind == ast.Con {
					k := wireSymKey{dir: fileDir, name: x.Name}
					if !slices.Contains(syms, k) {
						syms = append(syms, k)
					}
				}
			}
			return true
		})
		return syms
	}

	inspectNode := func(root ast.Node, enclosing *funcInfo) {
		// Track local variables initialized from exported wire constants (e.g. `p := "GET " + wire.SpecPath`).
		localVarSyms := map[string][]wireSymKey{}
		if enclosing != nil && enclosing.decl.Body != nil {
			ast.Inspect(enclosing.decl.Body, func(n ast.Node) bool {
				switch st := n.(type) {
				case *ast.AssignStmt:
					if len(st.Lhs) == 1 && len(st.Rhs) == 1 {
						if id, ok := st.Lhs[0].(*ast.Ident); ok {
							if syms := collectExprWireSyms(st.Rhs[0]); len(syms) > 0 {
								localVarSyms[id.Name] = syms
							}
						}
					}
				case *ast.ValueSpec:
					for i, id := range st.Names {
						if i < len(st.Values) {
							if syms := collectExprWireSyms(st.Values[i]); len(syms) > 0 {
								localVarSyms[id.Name] = syms
							}
						}
					}
				}
				return true
			})
		}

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
				if x.Recv != nil {
					ast.Inspect(x.Recv, func(rn ast.Node) bool {
						if rid, ok := rn.(*ast.Ident); ok {
							skipIdent[rid] = true
						}
						return true
					})
				}
			case *ast.Ident:
				if skipIdent[x] {
					return true
				}
				if syms := localVarSyms[x.Name]; len(syms) > 0 {
					line := set.PositionFor(x.Pos(), false).Line
					for _, rs := range regSpans {
						if line >= rs.start && line <= rs.end {
							for _, k := range syms {
								addConstOp(k, rs.op)
							}
						}
					}
					for _, cs := range callSpans {
						if line >= cs.start && line <= cs.end {
							for _, k := range syms {
								addConstOp(k, cs.op)
							}
						}
					}
				}
				if !x.IsExported() {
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
	if len(regSpans) > 0 || len(callSpans) > 0 {
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok {
				inspectNode(gen, nil)
			}
		}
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

func mentionsWireSymbol[T any](data []byte, symbols map[string]T) bool {
	for name := range symbols {
		if bytes.Contains(data, []byte(name)) {
			return true
		}
	}
	return false
}

// Keep a single representative decoder on a whole-file lookup. Prefer a
// strict reader, then stable source order regardless of map iteration.
func earlierDecode(a, b *wireuse.HandlerDecode) bool {
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	if (a.StrictAt == "") != (b.StrictAt == "") {
		return a.StrictAt != ""
	}
	if a.Location != b.Location {
		return a.Location < b.Location
	}
	if a.Call != b.Call {
		return a.Call < b.Call
	}
	return a.Type < b.Type
}
