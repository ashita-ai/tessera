package discovery

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

// GRPCOperationKey identifies a producer service and canonical gRPC operation
// (e.g. "shop.v1.Catalog/GetProduct").
type GRPCOperationKey struct {
	Service   string
	Operation string
}

// GRPCHandlerSpan links a discovered gRPC server implementation method to its
// registration (or declaration) location and physical line span.
type GRPCHandlerSpan struct {
	Location string
	Handler  HandlerSpan
}

type grpcServiceMethods struct {
	exact map[string]string // exact proto RPC name -> canonical op key
	lower map[string]string // lowercased RPC name -> canonical op key ("" if ambiguous)
}

func (m *grpcServiceMethods) match(name string, allowCamel bool) string {
	if m == nil || name == "" {
		return ""
	}
	if op := m.exact[name]; op != "" {
		return op
	}
	if !allowCamel {
		return ""
	}
	op := m.lower[strings.ToLower(name)]
	if op == "" {
		return ""
	}
	_, declared, _ := strings.Cut(op, "/")
	if declared == "" {
		return ""
	}
	if name == lowerFirstASCII(declared) || strings.EqualFold(name, declared) {
		return op
	}
	return ""
}

func lowerFirstASCII(s string) string {
	if s == "" || s[0] < 'A' || s[0] > 'Z' {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// GRPCRouteSpans scans source files belonging to services that own a `.proto`
// spec and maps Go, Python, JS/TS, and Java gRPC server implementations to
// their canonical RPC operations and physical line spans.
func GRPCRouteSpans(tree fs.FS, specs []AutoDetectSpec, services []domain.DiscoveredService) map[GRPCOperationKey][]GRPCHandlerSpan {
	if tree == nil || len(specs) == 0 || len(services) == 0 {
		return nil
	}
	// Map serviceName -> protoServiceShortName -> RPC methods.
	svcProto := map[string]map[string]*grpcServiceMethods{}
	for _, spec := range specs {
		if spec.Protocol != domain.ProtocolGRPC || spec.ServiceName == "" {
			continue
		}
		parsed, err := grpcengine.New().Parse(spec.Content)
		if err != nil {
			continue
		}
		for _, op := range parsed.Operations {
			full, method, ok := strings.Cut(op.Key, "/")
			if !ok || method == "" {
				continue
			}
			svcShort := full[strings.LastIndexByte(full, '.')+1:]
			if svcShort == "" {
				continue
			}
			if svcProto[spec.ServiceName] == nil {
				svcProto[spec.ServiceName] = map[string]*grpcServiceMethods{}
			}
			mm := svcProto[spec.ServiceName][svcShort]
			if mm == nil {
				mm = &grpcServiceMethods{exact: map[string]string{}, lower: map[string]string{}}
				svcProto[spec.ServiceName][svcShort] = mm
			}
			if prev, seen := mm.exact[method]; seen && prev != op.Key {
				mm.exact[method] = ""
			} else if !seen {
				mm.exact[method] = op.Key
			}
			low := strings.ToLower(method)
			if prev, seen := mm.lower[low]; seen && prev != op.Key {
				mm.lower[low] = ""
			} else if !seen {
				mm.lower[low] = op.Key
			}
		}
	}
	if len(svcProto) == 0 {
		return nil
	}

	type rootEntry struct {
		name string
		root string
	}
	var allRoots []rootEntry
	var targetServices []domain.DiscoveredService
	for _, svc := range services {
		root := normalizeServiceRoot(svc.RootPath)
		allRoots = append(allRoots, rootEntry{name: svc.Name, root: root})
		if svc.Source == grpcContractOnly || svcProto[svc.Name] == nil {
			continue
		}
		if svc.Kind != "" && svc.Kind != domain.NodeService {
			continue
		}
		targetServices = append(targetServices, svc)
	}
	if len(targetServices) == 0 {
		return nil
	}

	// Longest matching root prefix owns a file.
	ownerOf := func(rel string) string {
		bestName := ""
		bestLen := -1
		for _, r := range allRoots {
			if r.root == "." {
				if bestLen < 0 {
					bestName, bestLen = r.name, 0
				}
				continue
			}
			if rel == r.root || strings.HasPrefix(rel, r.root+"/") {
				if len(r.root) > bestLen {
					bestName, bestLen = r.name, len(r.root)
				}
			}
		}
		return bestName
	}

	out := map[GRPCOperationKey][]GRPCHandlerSpan{}
	remaining := 32 << 20
	addSpan := func(service, opKey, loc string, span HandlerSpan) {
		if service == "" || opKey == "" || span.File == "" || span.Start <= 0 || span.End < span.Start {
			return
		}
		if loc == "" {
			loc = fmt.Sprintf("%s:%d", span.File, span.Start)
		}
		k := GRPCOperationKey{Service: service, Operation: opKey}
		item := GRPCHandlerSpan{Location: loc, Handler: span}
		if !slices.Contains(out[k], item) {
			out[k] = append(out[k], item)
		}
	}

	slices.SortFunc(targetServices, func(a, b domain.DiscoveredService) int {
		return strings.Compare(a.Name, b.Name)
	})
	for _, svc := range targetServices {
		if remaining <= 0 {
			break
		}
		protoSvcs := svcProto[svc.Name]
		root := normalizeServiceRoot(svc.RootPath)
		if root != "." && !grpcValidDir(tree, root) {
			continue
		}
		goDirs := map[string][]string{}
		var pyFiles, jsFiles, javaFiles []string
		fileCount := 0
		const maxServiceFiles = 2048

		_ = fs.WalkDir(tree, root, func(rel string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if rel != root {
					base := d.Name()
					if skipDirs[base] || strings.HasPrefix(base, ".") {
						return fs.SkipDir
					}
					if !grpcValidDir(tree, rel) {
						return fs.SkipDir
					}
					if owner := ownerOf(rel); owner != "" && owner != svc.Name {
						return fs.SkipDir
					}
				}
				return nil
			}
			if !d.Type().IsRegular() || fileCount >= maxServiceFiles {
				return nil
			}
			if owner := ownerOf(rel); owner != "" && owner != svc.Name {
				return nil
			}
			if isGeneratedGRPCPath(rel) {
				return nil
			}
			base := path.Base(rel)
			lowerBase := strings.ToLower(base)
			switch {
			case goSpanFile(base):
				fileCount++
				dir := path.Dir(rel)
				goDirs[dir] = append(goDirs[dir], rel)
			case strings.HasSuffix(lowerBase, ".py") && !isTestFile(lowerBase):
				fileCount++
				pyFiles = append(pyFiles, rel)
			case jsSpanFile(rel):
				fileCount++
				jsFiles = append(jsFiles, rel)
			case strings.HasSuffix(base, ".java") && javaApplicationSource(rel):
				fileCount++
				javaFiles = append(javaFiles, rel)
			}
			return nil
		})

		for _, dir := range sortedKeys(goDirs) {
			if remaining <= 0 {
				break
			}
			files := goDirs[dir]
			slices.Sort(files)
			grpcGoHandlerSpans(tree, svc.Name, files, protoSvcs, &remaining, addSpan)
		}
		slices.Sort(pyFiles)
		for _, rel := range pyFiles {
			if remaining <= 0 {
				break
			}
			if !pythonSourceFile(tree, rel) {
				continue
			}
			data, ok := readCandidate(tree, rel, int64(min(remaining, 1<<20)))
			if !ok {
				continue
			}
			remaining -= len(data)
			if !bytes.Contains(data, []byte("Servicer")) || isGeneratedGRPCContent(data) {
				continue
			}
			grpcPythonHandlerSpans(svc.Name, rel, string(data), protoSvcs, addSpan)
		}
		slices.Sort(jsFiles)
		for _, rel := range jsFiles {
			if remaining <= 0 {
				break
			}
			if !pythonSourceFile(tree, rel) {
				continue
			}
			data, ok := readCandidate(tree, rel, int64(min(remaining, 1<<20)))
			if !ok {
				continue
			}
			remaining -= len(data)
			if !bytes.Contains(data, []byte("addService")) || isGeneratedGRPCContent(data) {
				continue
			}
			grpcJSHandlerSpans(svc.Name, rel, string(data), protoSvcs, addSpan)
		}
		slices.Sort(javaFiles)
		for _, rel := range javaFiles {
			if remaining <= 0 {
				break
			}
			if !pythonSourceFile(tree, rel) {
				continue
			}
			data, ok := readCandidate(tree, rel, int64(min(remaining, 1<<20)))
			if !ok {
				continue
			}
			remaining -= len(data)
			if !bytes.Contains(data, []byte("ImplBase")) || isGeneratedGRPCContent(data) {
				continue
			}
			grpcJavaHandlerSpans(svc.Name, rel, string(data), protoSvcs, addSpan)
		}
	}

	for k, list := range out {
		slices.SortFunc(list, func(a, b GRPCHandlerSpan) int {
			return cmp.Or(strings.Compare(a.Handler.File, b.Handler.File), cmp.Compare(a.Handler.Start, b.Handler.Start), strings.Compare(a.Location, b.Location))
		})
		out[k] = list
	}
	return out
}

func normalizeServiceRoot(root string) string {
	root = strings.TrimSpace(strings.ReplaceAll(root, "\\", "/"))
	root = path.Clean(root)
	if root == "" || root == "/" {
		return "."
	}
	return strings.TrimPrefix(root, "./")
}

func grpcValidDir(tree fs.FS, dir string) bool {
	links, ok := tree.(fs.ReadLinkFS)
	if !ok {
		return true
	}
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

func isGeneratedGRPCPath(rel string) bool {
	for _, suffix := range []string{".pb.go", "_pb2.py", "_pb2_grpc.py", "_grpc_pb.js", ".pb.js", ".pb.ts"} {
		if strings.HasSuffix(rel, suffix) {
			return true
		}
	}
	return strings.Contains("/"+rel, "/generated/") || strings.Contains("/"+rel, "/generated-sources/")
}

func isGeneratedGRPCContent(data []byte) bool {
	return bytes.Contains(data, []byte("DO NOT EDIT")) ||
		bytes.Contains(data, []byte("Generated by the protocol buffer compiler")) ||
		bytes.Contains(data, []byte("@Generated("))
}

// --- Go gRPC Server Handlers ---

func grpcGoHandlerSpans(
	tree fs.FS,
	service string,
	files []string,
	protoSvcs map[string]*grpcServiceMethods,
	remaining *int,
	emit func(service, opKey, loc string, span HandlerSpan),
) {
	if len(files) > 512 {
		return
	}
	type parsedGoFile struct {
		path string
		set  *token.FileSet
		file *ast.File
	}
	var parsed []parsedGoFile
	ctors := map[string]string{}              // func name -> first return local type name
	structFields := map[string]map[string]string{} // struct name -> field name -> local type name
	methods := map[string]map[string]HandlerSpan{} // receiver type -> method name -> span
	dupMethods := map[string]map[string]bool{}
	impls := map[string]map[string]string{}   // receiver type -> protoSvc -> regLocation ("" if embed-only)

	recordImpl := func(recvType, svcName, regLoc string) {
		if recvType == "" || protoSvcs[svcName] == nil {
			return
		}
		if impls[recvType] == nil {
			impls[recvType] = map[string]string{}
		}
		if prev, seen := impls[recvType][svcName]; !seen || (prev == "" && regLoc != "") {
			impls[recvType][svcName] = regLoc
		}
	}

	for _, rel := range files {
		if *remaining <= 0 {
			break
		}
		if !pythonSourceFile(tree, rel) {
			continue
		}
		data, ok := readCandidate(tree, rel, int64(min(*remaining, 1<<20)))
		if !ok {
			continue
		}
		*remaining -= len(data)
		if isGeneratedGRPCContent(data) {
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, rel, data, parser.ParseComments)
		if err != nil || ast.IsGenerated(file) {
			continue
		}
		parsed = append(parsed, parsedGoFile{path: rel, set: set, file: file})

		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ast.Unparen(ts.Type).(*ast.StructType)
					if !ok {
						continue
					}
					fields := map[string]string{}
					for _, f := range st.Fields.List {
						if len(f.Names) == 0 {
							if svcName := grpcGoEmbeddedUnimplemented(f.Type); svcName != "" {
								recordImpl(ts.Name.Name, svcName, "")
							}
							continue
						}
						if lt := localTypeName(f.Type); lt != "" {
							for _, id := range f.Names {
								fields[id.Name] = lt
							}
						}
					}
					if len(fields) > 0 {
						structFields[ts.Name.Name] = fields
					}
				}
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				if d.Recv == nil {
					if d.Type.Results != nil && d.Type.Results.NumFields() > 0 {
						if lt := localTypeName(d.Type.Results.List[0].Type); lt != "" {
							ctors[d.Name.Name] = lt
						}
					}
					continue
				}
				if len(d.Recv.List) != 1 {
					continue
				}
				recv := localTypeName(d.Recv.List[0].Type)
				if recv == "" {
					continue
				}
				if methods[recv] == nil {
					methods[recv] = map[string]HandlerSpan{}
					dupMethods[recv] = map[string]bool{}
				}
				if dupMethods[recv][d.Name.Name] {
					continue
				}
				if _, seen := methods[recv][d.Name.Name]; seen {
					delete(methods[recv], d.Name.Name)
					dupMethods[recv][d.Name.Name] = true
					continue
				}
				methods[recv][d.Name.Name] = goFunctionSpan(set, d, rel, recv+"."+d.Name.Name)
			}
		}
	}

	// Pass 2: inspect Register<Svc>Server(s, impl) calls.
	for _, pf := range parsed {
		for _, decl := range pf.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			varTypes := map[*ast.Object]string{}
			resolveExpr := func(x ast.Expr) string {
				return grpcGoResolveImplType(x, varTypes, ctors, structFields)
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Field:
					if lt := localTypeName(x.Type); lt != "" {
						for _, id := range x.Names {
							if id.Obj != nil {
								varTypes[id.Obj] = lt
							}
						}
					}
				case *ast.ValueSpec:
					typ := localTypeName(x.Type)
					if typ == "" && len(x.Values) == 1 {
						typ = resolveExpr(x.Values[0])
					}
					if typ != "" {
						for _, id := range x.Names {
							if id.Obj != nil {
								varTypes[id.Obj] = typ
							}
						}
					}
				case *ast.AssignStmt:
					if len(x.Lhs) == 1 && len(x.Rhs) == 1 {
						if id, ok := x.Lhs[0].(*ast.Ident); ok && id.Obj != nil {
							if typ := resolveExpr(x.Rhs[0]); typ != "" {
								varTypes[id.Obj] = typ
							}
						}
					}
				case *ast.CallExpr:
					if len(x.Args) < 2 {
						return true
					}
					callName := goCallName(x)
					svcName, ok := grpcGoRegisterServiceName(callName)
					if !ok || protoSvcs[svcName] == nil {
						return true
					}
					recv := resolveExpr(x.Args[1])
					if recv == "" {
						return true
					}
					regLoc := fmt.Sprintf("%s:%d", pf.path, pf.set.PositionFor(x.Pos(), false).Line)
					recordImpl(recv, svcName, regLoc)
				}
				return true
			})
		}
	}

	for _, recv := range sortedKeys(impls) {
		recvMethods := methods[recv]
		if len(recvMethods) == 0 {
			continue
		}
		for _, svcName := range sortedKeys(impls[recv]) {
			regLoc := impls[recv][svcName]
			mm := protoSvcs[svcName]
			for _, methodName := range sortedKeys(recvMethods) {
				opKey := mm.match(methodName, false)
				if opKey == "" {
					continue
				}
				emit(service, opKey, regLoc, recvMethods[methodName])
			}
		}
	}
}

func grpcGoRegisterServiceName(callName string) (string, bool) {
	rest, ok := strings.CutPrefix(callName, "Register")
	if !ok {
		return "", false
	}
	svc, ok := strings.CutSuffix(rest, "Server")
	if !ok || svc == "" {
		return "", false
	}
	return svc, true
}

func grpcGoEmbeddedUnimplemented(expr ast.Expr) string {
	expr = ast.Unparen(expr)
	if ptr, ok := expr.(*ast.StarExpr); ok {
		expr = ast.Unparen(ptr.X)
	}
	var name string
	switch t := expr.(type) {
	case *ast.Ident:
		name = t.Name
	case *ast.SelectorExpr:
		name = t.Sel.Name
	default:
		return ""
	}
	for _, prefix := range []string{"Unimplemented", "Unsafe"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			if svc, ok := strings.CutSuffix(rest, "Server"); ok && svc != "" {
				return svc
			}
		}
	}
	return ""
}

func grpcGoResolveImplType(expr ast.Expr, varTypes map[*ast.Object]string, ctors map[string]string, structFields map[string]map[string]string) string {
	expr = ast.Unparen(expr)
	if u, ok := expr.(*ast.UnaryExpr); ok && u.Op == token.AND {
		expr = ast.Unparen(u.X)
	}
	switch e := expr.(type) {
	case *ast.CompositeLit:
		return localTypeName(e.Type)
	case *ast.Ident:
		if e.Obj != nil {
			return varTypes[e.Obj]
		}
	case *ast.CallExpr:
		if id, ok := e.Fun.(*ast.Ident); ok {
			if id.Name == "new" && len(e.Args) == 1 {
				return localTypeName(e.Args[0])
			}
			return ctors[id.Name]
		}
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok && id.Obj != nil {
			if owner := varTypes[id.Obj]; owner != "" {
				return structFields[owner][e.Sel.Name]
			}
		}
	}
	return ""
}

// --- Python gRPC Server Handlers ---

func grpcPythonHandlerSpans(
	service, file, src string,
	protoSvcs map[string]*grpcServiceMethods,
	emit func(service, opKey, loc string, span HandlerSpan),
) {
	type pyClass struct {
		name, svc string
		indent    int
	}
	type pyMethod struct {
		span   HandlerSpan
		opKey  string
		svc    string
		indent int
	}

	var classes []pyClass
	var active *pyMethod
	var pendingDecLine, pendingDecIndent int
	var last jsToken
	var end int
	lines := strings.Split(src, "\n")

	// Track `add_<Svc>Servicer_to_server(...)` registration lines in the same file.
	regLines := map[string]string{}
	type pendingEmit struct {
		opKey, svc string
		span       HandlerSpan
	}
	var finished []pendingEmit

	closeMethod := func() {
		if active == nil {
			return
		}
		if end >= active.span.End {
			active.span.End = end
			finished = append(finished, pendingEmit{opKey: active.opKey, svc: active.svc, span: active.span})
		}
		active = nil
	}

	advance := func(line, indent int) {
		for i := end; i < line-1 && i < len(lines); i++ {
			if s := strings.TrimSpace(lines[i]); s != "" && !strings.HasPrefix(s, "#") {
				active = nil
				pendingDecLine = 0
				return
			}
		}
		if active != nil && indent <= active.indent {
			closeMethod()
		}
		for len(classes) > 0 && indent <= classes[len(classes)-1].indent {
			classes = classes[:len(classes)-1]
		}
	}

	pythonStatementLines(src, func(ts []jsToken, indent, line int) {
		first := ts[0]
		if !last.literal && last.value == "\\" {
			last, end = ts[len(ts)-1], line
			return
		}
		advance(first.line, indent)
		last, end = ts[len(ts)-1], line

		// Check for add_<Svc>Servicer_to_server(...) registration call.
		for i, tok := range ts {
			if tok.literal || tok.skipped || i+1 >= len(ts) || !startsTokens(ts[i+1:], "(") {
				continue
			}
			if rest, ok := strings.CutPrefix(tok.value, "add_"); ok {
				if svc, ok := strings.CutSuffix(rest, "Servicer_to_server"); ok && protoSvcs[svc] != nil {
					if _, seen := regLines[svc]; !seen {
						regLines[svc] = fmt.Sprintf("%s:%d", file, tok.line)
					} else {
						regLines[svc] = ""
					}
				}
			}
		}

		if pendingDecLine > 0 && indent != pendingDecIndent {
			pendingDecLine = 0
		}

		if !first.literal && first.value == "class" {
			pendingDecLine = 0
			if clsName, svcName, ok := pyServicerClassHeader(ts, protoSvcs); ok {
				classes = append(classes, pyClass{name: clsName, svc: svcName, indent: indent})
			}
			return
		}

		if len(classes) == 0 || active != nil {
			return
		}
		cls := classes[len(classes)-1]
		if indent <= cls.indent {
			return
		}
		if !first.literal && first.value == "@" {
			if pendingDecLine == 0 {
				pendingDecLine, pendingDecIndent = first.line, indent
			}
			return
		}
		if methodName, _, _, ok := pyDefHeader(ts); ok {
			startLine := first.line
			if pendingDecLine > 0 && pendingDecIndent == indent {
				startLine = pendingDecLine
			}
			pendingDecLine = 0
			opKey := protoSvcs[cls.svc].match(methodName, false)
			if opKey == "" {
				return
			}
			endLine := end
			if !last.literal && last.value == ":" {
				endLine++
			}
			active = &pyMethod{
				span:   HandlerSpan{File: file, Name: cls.name + "." + methodName, Start: startLine, End: endLine},
				opKey:  opKey,
				svc:    cls.svc,
				indent: indent,
			}
			return
		}
		pendingDecLine = 0
	})
	advance(len(lines)+1, -1)

	for _, item := range finished {
		emit(service, item.opKey, regLines[item.svc], item.span)
	}
}

func pyServicerClassHeader(ts []jsToken, protoSvcs map[string]*grpcServiceMethods) (className, svcName string, ok bool) {
	if len(ts) < 6 || !startsTokens(ts, "class") || ts[1].literal || ts[1].skipped || !jsName.MatchString(ts[1].value) || !startsTokens(ts[2:], "(") {
		return "", "", false
	}
	closeParen := jsMatchDelim(ts, 2)
	if closeParen < 0 {
		return "", "", false
	}
	for _, base := range jsCallParts(ts[3:closeParen]) {
		if len(base) == 0 {
			continue
		}
		last := base[len(base)-1]
		if last.literal || last.skipped {
			continue
		}
		if svc, found := strings.CutSuffix(last.value, "Servicer"); found && protoSvcs[svc] != nil {
			return ts[1].value, svc, true
		}
	}
	return "", "", false
}

// --- JS/TS gRPC Server Handlers ---

func grpcJSHandlerSpans(
	service, file, src string,
	protoSvcs map[string]*grpcServiceMethods,
	emit func(service, opKey, loc string, span HandlerSpan),
) {
	tokens, _ := jsTokens(src)
	if len(tokens) == 0 {
		return
	}
	funcs := jsIndexFileFunctions(file, tokens)
	// Index same-file `const impl = { ... }` object literals for `addService(svc, impl)`.
	objLits := map[string][2]int{}
	braceDepth := 0
	for i := 0; i < len(tokens); i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "{":
			braceDepth++
			continue
		case "}":
			if braceDepth > 0 {
				braceDepth--
			}
			continue
		}
		if braceDepth == 0 && i+3 < len(tokens) &&
			(startsTokens(tokens[i:], "const") || startsTokens(tokens[i:], "let") || startsTokens(tokens[i:], "var")) &&
			!tokens[i+1].literal && !tokens[i+1].skipped && jsName.MatchString(tokens[i+1].value) {
			k := i + 2
			if k < len(tokens) && startsTokens(tokens[k:], ":") {
				if rest := jsSkipTypeAnnotation(tokens[k:]); rest != nil {
					k = len(tokens) - len(rest)
				}
			}
			if k+1 < len(tokens) && startsTokens(tokens[k:], "=") && startsTokens(tokens[k+1:], "{") {
				if closeIdx := jsMatchDelim(tokens, k+1); closeIdx > k+1 {
					objLits[tokens[i+1].value] = [2]int{k + 1, closeIdx}
				}
			}
		}
	}

	for i := 0; i < len(tokens); i++ {
		if tokens[i].literal || tokens[i].skipped || tokens[i].value != "addService" {
			continue
		}
		if i == 0 || !startsTokens(tokens[i-1:], ".") {
			continue
		}
		openIdx := jsSkipGenerics(tokens, i+1)
		if openIdx >= len(tokens) || !startsTokens(tokens[openIdx:], "(") {
			continue
		}
		closeIdx := jsMatchDelim(tokens, openIdx)
		if closeIdx < 0 {
			continue
		}
		argRanges := jsTopLevelArgRanges(tokens, openIdx+1, closeIdx)
		if len(argRanges) < 2 {
			continue
		}
		svcName := grpcJSMatchServiceArg(tokens[argRanges[0][0]:argRanges[0][1]], protoSvcs)
		if svcName == "" {
			continue
		}
		mm := protoSvcs[svcName]

		objStart, objEnd := -1, -1
		a1Start, a1End := argRanges[1][0], argRanges[1][1]
		if a1Start < a1End && startsTokens(tokens[a1Start:], "{") {
			if c := jsMatchDelim(tokens, a1Start); c > a1Start && c < a1End {
				objStart, objEnd = a1Start, c
			}
		} else if a1End == a1Start+1 && !tokens[a1Start].literal && !tokens[a1Start].skipped && jsName.MatchString(tokens[a1Start].value) {
			if r, ok := objLits[tokens[a1Start].value]; ok {
				objStart, objEnd = r[0], r[1]
			}
		}
		if objStart < 0 {
			continue
		}
		grpcJSExtractObjectHandlers(service, file, tokens, objStart, objEnd, mm, funcs, emit)
	}
}

func jsTopLevelArgRanges(tokens []jsToken, start, end int) [][2]int {
	var ranges [][2]int
	parens, brackets, braces := 0, 0, 0
	cur := start
	for i := start; i < end; i++ {
		if tokens[i].literal || tokens[i].skipped {
			continue
		}
		switch tokens[i].value {
		case "(":
			parens++
		case ")":
			if parens > 0 {
				parens--
			}
		case "[":
			brackets++
		case "]":
			if brackets > 0 {
				brackets--
			}
		case "{":
			braces++
		case "}":
			if braces > 0 {
				braces--
			}
		case ",":
			if parens == 0 && brackets == 0 && braces == 0 {
				if cur < i {
					ranges = append(ranges, [2]int{cur, i})
				}
				cur = i + 1
			}
		}
	}
	if cur < end {
		ranges = append(ranges, [2]int{cur, end})
	}
	return ranges
}

func grpcJSMatchServiceArg(arg []jsToken, protoSvcs map[string]*grpcServiceMethods) string {
	matched := ""
	for _, tok := range arg {
		if tok.literal || tok.skipped || !jsName.MatchString(tok.value) {
			continue
		}
		cand := ""
		if protoSvcs[tok.value] != nil {
			cand = tok.value
		} else if base, ok := strings.CutSuffix(tok.value, "Service"); ok && protoSvcs[base] != nil {
			cand = base
		}
		if cand != "" {
			if matched != "" && matched != cand {
				return ""
			}
			matched = cand
		}
	}
	return matched
}

func grpcJSExtractObjectHandlers(
	service, file string,
	tokens []jsToken,
	objStart, objEnd int,
	mm *grpcServiceMethods,
	funcs map[string]HandlerSpan,
	emit func(service, opKey, loc string, span HandlerSpan),
) {
	props := jsTopLevelArgRanges(tokens, objStart+1, objEnd)
	for _, prop := range props {
		pStart, pEnd := prop[0], prop[1]
		if pStart >= pEnd {
			continue
		}
		entryLine := tokens[pStart].line
		k := pStart
		if startsTokens(tokens[k:], "async") {
			k++
		}
		if k >= pEnd || tokens[k].literal || tokens[k].skipped || !jsName.MatchString(tokens[k].value) {
			continue
		}
		propName := tokens[k].value
		opKey := mm.match(propName, true)
		if opKey == "" {
			continue
		}
		loc := fmt.Sprintf("%s:%d", file, entryLine)

		// Form 1: shorthand property `{ getProduct }`
		if k+1 == pEnd {
			if fnSpan, ok := funcs[propName]; ok {
				emit(service, opKey, loc, fnSpan)
			}
			continue
		}

		// Form 2: shorthand method `[async] getProduct(...) { ... }`
		if startsTokens(tokens[k+1:], "(") {
			closeParen := jsMatchDelim(tokens, k+1)
			if closeParen > k+1 && closeParen < pEnd {
				bodyStart := jsFindBodyBrace(tokens[:pEnd], closeParen+1)
				if bodyStart > closeParen {
					if closeBrace := jsMatchDelim(tokens[:pEnd], bodyStart); closeBrace > bodyStart {
						emit(service, opKey, loc, HandlerSpan{
							File:  file,
							Name:  propName,
							Start: entryLine,
							End:   tokens[closeBrace].line,
						})
					}
				}
			}
			continue
		}

		// Form 3: `getProduct: <value>`
		if startsTokens(tokens[k+1:], ":") && k+2 < pEnd {
			valStart := k + 2
			// Single identifier referencing a same-file function.
			if valStart+1 == pEnd && !tokens[valStart].literal && !tokens[valStart].skipped && jsName.MatchString(tokens[valStart].value) {
				if fnSpan, ok := funcs[tokens[valStart].value]; ok {
					emit(service, opKey, loc, fnSpan)
					continue
				}
			}
			if endIdx, ok := jsFunctionEnd(tokens[:pEnd], valStart); ok {
				emit(service, opKey, loc, HandlerSpan{
					File:  file,
					Name:  propName,
					Start: entryLine,
					End:   tokens[endIdx].line,
				})
			}
		}
	}
}

// --- Java gRPC Server Handlers ---

func grpcJavaHandlerSpans(
	service, file, src string,
	protoSvcs map[string]*grpcServiceMethods,
	emit func(service, opKey, loc string, span HandlerSpan),
) {
	tokens := javaTokens(src)
	if len(tokens) == 0 {
		return
	}
	start, parens := 0, 0
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(":
			parens++
		case ")":
			if parens > 0 {
				parens--
			}
		case ";":
			if parens == 0 {
				start = i + 1
			}
		case "{":
			if parens != 0 {
				continue
			}
			header := tokens[start:i]
			if className, svcName, ok := javaGRPCImplClassHeader(header, protoSvcs); ok {
				closeIdx := javaMatchBrace(tokens, i)
				if closeIdx > i {
					grpcJavaClassMethods(service, file, className, protoSvcs[svcName], tokens[i+1:closeIdx], emit)
				}
			}
			start = i + 1
		case "}":
			if parens == 0 {
				start = i + 1
			}
		}
	}
}

func javaGRPCImplClassHeader(header []jsToken, protoSvcs map[string]*grpcServiceMethods) (className, svcName string, ok bool) {
	for i := 0; i < len(header); i++ {
		if header[i].literal || header[i].skipped || header[i].value != "class" {
			continue
		}
		if i+1 >= len(header) || header[i+1].literal || !jsName.MatchString(header[i+1].value) {
			return "", "", false
		}
		className = header[i+1].value
		for j := i + 2; j < len(header); j++ {
			if header[j].literal || header[j].skipped || header[j].value != "extends" {
				continue
			}
			// Walk qualified type name `pkg.SvcGrpc.SvcImplBase` or `SvcImplBase`.
			k := j + 1
			for k+2 < len(header) && !header[k+1].literal && header[k+1].value == "." {
				k += 2
			}
			if k < len(header) && !header[k].literal {
				if svc, found := strings.CutSuffix(header[k].value, "ImplBase"); found && protoSvcs[svc] != nil {
					return className, svc, true
				}
			}
		}
		return "", "", false
	}
	return "", "", false
}

func grpcJavaClassMethods(
	service, file, className string,
	mm *grpcServiceMethods,
	body []jsToken,
	emit func(service, opKey, loc string, span HandlerSpan),
) {
	start, parens := 0, 0
	for i := 0; i < len(body); i++ {
		t := body[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(":
			parens++
		case ")":
			if parens > 0 {
				parens--
			}
		case ";":
			if parens == 0 {
				start = i + 1
			}
		case "{":
			if parens != 0 {
				continue
			}
			closeIdx := javaMatchBrace(body, i)
			if closeIdx < 0 {
				return
			}
			header := body[start:i]
			if methodName, methodLine := javaMethodSignatureName(header); methodName != "" {
				if opKey := mm.match(methodName, true); opKey != "" {
					span := HandlerSpan{
						File:  file,
						Name:  className + "." + methodName,
						Start: header[0].line,
						End:   body[closeIdx].line,
					}
					loc := fmt.Sprintf("%s:%d", file, methodLine)
					emit(service, opKey, loc, span)
				}
			}
			i = closeIdx
			start = closeIdx + 1
		case "}":
			if parens == 0 {
				start = i + 1
			}
		}
	}
}

func javaMethodSignatureName(header []jsToken) (string, int) {
	for i := 0; i < len(header); i++ {
		t := header[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "=", "class", "interface", "enum", "record":
			return "", 0
		case "@":
			i++
			for i+2 < len(header) && !header[i+1].literal && header[i+1].value == "." {
				i += 2
			}
			if i+1 < len(header) && !header[i+1].literal && header[i+1].value == "(" {
				closeIdx := javaMatchParen(header, i+1)
				if closeIdx < 0 {
					return "", 0
				}
				i = closeIdx
			}
		case "(":
			if i > 0 && !header[i-1].literal && !header[i-1].skipped && jsName.MatchString(header[i-1].value) {
				return header[i-1].value, header[i-1].line
			}
			return "", 0
		}
	}
	return "", 0
}
