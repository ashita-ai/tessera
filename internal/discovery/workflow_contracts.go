package discovery

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

const maxWorkflowFanOut = 8

type workflowEvent struct {
	service  string
	engine   string // "temporal" or "dbos"
	kind     string // "WORKFLOW" or "ACTIVITY"
	role     string // "worker" or "caller"
	name     string // workflow or activity name
	queue    string // taskQueue or queueName (optional)
	location string // repository-relative file:line
}

func (e workflowEvent) opKey() string {
	return e.kind + " " + e.name
}

func (e workflowEvent) host() string {
	return e.engine + ":" + e.queue
}

type workflowQueueHint struct {
	service    string
	engine     string
	queue      string
	opNames    map[string]bool // optional explicit workflow/activity names bound to this queue
	opKinds    map[string]string // opName -> "WORKFLOW" or "ACTIVITY" (fallback if no @defn found)
	location   string
}

type goWorkflowDirConstKey struct {
	service string
	dir     string
	name    string
}

type goWorkflowPkgConstKey struct {
	service string
	pkg     string
	name    string
}

type goWorkflowSharedConstKey struct {
	pkg  string
	name string
}

type pendingGoWorkflowFile struct {
	service string
	relPath string
	content string
	svcEnvs map[string]string
}

type jsExportedFn struct {
	name     string
	location string
}

type pendingTSActivityImport struct {
	service    string
	fromFile   string
	importSpec string
	queue      string
}

type workflowContractIndex struct {
	events              []workflowEvent
	queueHints          []workflowQueueHint
	serviceEnvs         map[string]map[string]string
	goDirConsts         map[goWorkflowDirConstKey]string
	goPkgConsts         map[goWorkflowPkgConstKey]string
	goSharedPkgConsts   map[goWorkflowSharedConstKey]string
	pendingGo           []pendingGoWorkflowFile
	jsExports           map[string][]jsExportedFn
	pendingTSActivities []pendingTSActivityImport
}

func newWorkflowContractIndex(svcs map[string]*serviceRecord) *workflowContractIndex {
	idx := &workflowContractIndex{
		serviceEnvs:       map[string]map[string]string{},
		goDirConsts:       map[goWorkflowDirConstKey]string{},
		goPkgConsts:       map[goWorkflowPkgConstKey]string{},
		goSharedPkgConsts: map[goWorkflowSharedConstKey]string{},
		jsExports:         map[string][]jsExportedFn{},
	}
	for name, rec := range svcs {
		if rec == nil || len(rec.envVars) == 0 {
			continue
		}
		m := map[string]string{}
		for _, ev := range rec.envVars {
			k := strings.ToUpper(strings.TrimSpace(ev.key))
			v := strings.TrimSpace(ev.value)
			if k == "" || v == "" || strings.Contains(v, "$") || strings.Contains(v, "{{") {
				continue
			}
			if _, exists := m[k]; !exists {
				m[k] = v
			}
		}
		if len(m) > 0 {
			idx.serviceEnvs[name] = m
		}
	}
	return idx
}

var reValidWorkflowName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.:/-]{0,127}$`)

func validWorkflowName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	if strings.Contains(name, "://") || strings.ContainsAny(name, " \t\r\n?#=@{}*()") {
		return false
	}
	return reValidWorkflowName.MatchString(name)
}

func (idx *workflowContractIndex) add(ev workflowEvent) {
	ev.name = strings.TrimSpace(ev.name)
	ev.queue = strings.TrimSpace(ev.queue)
	if ev.service == "" || ev.engine == "" || ev.kind == "" || ev.role == "" || ev.location == "" {
		return
	}
	if !validWorkflowName(ev.name) {
		return
	}
	if ev.queue != "" && !validQueueName(ev.queue) {
		ev.queue = ""
	}
	idx.events = append(idx.events, ev)
}

func (idx *workflowContractIndex) observe(svcName, relPath, content string) {
	ext := strings.ToLower(filepath.Ext(relPath))
	svcEnvs := idx.serviceEnvs[svcName]
	switch ext {
	case ".go":
		if isGeneratedGoFile(relPath, content) {
			return
		}
		idx.observeGo(svcName, relPath, content, svcEnvs)
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		idx.observeJS(svcName, relPath, content, svcEnvs)
	case ".java":
		if !javaApplicationSource(relPath) {
			return
		}
		idx.observeJava(svcName, relPath, content, svcEnvs)
	}
}

func (idx *workflowContractIndex) resolve(signalsBySvc map[string]*codeSignals, res *AutoDetectResult, addDep func(domain.InferredDepInfo)) {
	idx.flushPendingGo()
	idx.flushPendingTSActivities()
	if len(idx.events) == 0 {
		return
	}

	// Propagate worker taskQueue hints within the same service/engine to registrations
	// that did not specify a queue inline (e.g. Python @workflow.defn + Worker(task_queue=...)).
	type svcEng struct{ service, engine string }
	svcQueues := map[svcEng]map[string]bool{}
	explicitQueue := map[svcEng]map[string]string{} // opName -> queue
	existingWorker := map[string]bool{}
	for _, ev := range idx.events {
		if ev.role == "worker" {
			existingWorker[ev.service+"\x00"+ev.engine+"\x00"+ev.kind+"\x00"+ev.name] = true
		}
	}
	for _, h := range idx.queueHints {
		k := svcEng{h.service, h.engine}
		if h.queue != "" {
			if svcQueues[k] == nil {
				svcQueues[k] = map[string]bool{}
			}
			svcQueues[k][h.queue] = true
		}
		for opName := range h.opNames {
			if h.queue != "" {
				if explicitQueue[k] == nil {
					explicitQueue[k] = map[string]string{}
				}
				explicitQueue[k][opName] = h.queue
			}
			if kind := h.opKinds[opName]; kind != "" {
				wkey := h.service + "\x00" + h.engine + "\x00" + kind + "\x00" + opName
				if !existingWorker[wkey] {
					existingWorker[wkey] = true
					idx.add(workflowEvent{
						service: h.service, engine: h.engine, kind: kind, role: "worker",
						name: opName, queue: h.queue, location: h.location,
					})
				}
			}
		}
	}
	for i := range idx.events {
		ev := &idx.events[i]
		if ev.role != "worker" || ev.queue != "" {
			continue
		}
		k := svcEng{ev.service, ev.engine}
		if q := explicitQueue[k][ev.name]; q != "" {
			ev.queue = q
			continue
		}
		if qs := svcQueues[k]; len(qs) == 1 {
			for q := range qs {
				ev.queue = q
			}
		}
	}

	slices.SortFunc(idx.events, func(a, b workflowEvent) int {
		return cmp.Or(
			cmp.Compare(a.service, b.service),
			cmp.Compare(a.role, b.role),
			cmp.Compare(a.engine, b.engine),
			cmp.Compare(a.kind, b.kind),
			cmp.Compare(a.name, b.name),
			cmp.Compare(a.queue, b.queue),
			cmp.Compare(a.location, b.location),
		)
	})

	type opLookup struct{ engine, opKey string }
	workersByOp := map[opLookup][]workflowEvent{}

	for _, ev := range idx.events {
		if ev.role != "worker" {
			continue
		}
		opKey := ev.opKey()
		if sig := signalsBySvc[ev.service]; sig != nil {
			if !sig.routes[opKey] {
				sig.routes[opKey] = true
				sig.locations[opKey] = ev.location
			}
		}
		res.Endpoints = append(res.Endpoints, DiscoveredEndpoint{
			ServiceName: ev.service,
			Host:        ev.host(),
			BasePath:    opKey,
			Source:      "workflow",
		})
		lk := opLookup{ev.engine, opKey}
		workersByOp[lk] = append(workersByOp[lk], ev)
	}

	for _, ev := range idx.events {
		if ev.role != "caller" {
			continue
		}
		opKey := ev.opKey()
		res.OutboundCalls = append(res.OutboundCalls, DiscoveredOutboundCall{
			Consumer:     ev.service,
			Protocol:     "workflow",
			OperationKey: opKey,
			TargetHost:   ev.host(),
			CallSite:     ev.location,
		})

		candidates := workersByOp[opLookup{ev.engine, opKey}]
		if len(candidates) == 0 {
			continue
		}

		// Filter by queue compatibility: if both specify non-empty queues, they must match.
		var crossQueueMatches []workflowEvent
		var crossUntypedMatches []workflowEvent
		var sameMatches []workflowEvent
		for _, w := range candidates {
			if ev.queue != "" && w.queue != "" && ev.queue != w.queue {
				continue
			}
			if w.service != ev.service {
				if ev.queue != "" && w.queue != "" && ev.queue == w.queue {
					crossQueueMatches = append(crossQueueMatches, w)
				} else {
					crossUntypedMatches = append(crossUntypedMatches, w)
				}
			} else {
				sameMatches = append(sameMatches, w)
			}
		}

		// Emit cross-service edges:
		// 1. Explicit matching queue name binds consumer -> producer(s) (capped fan-out).
		// 2. Queue-agnostic fallback ONLY when the caller's service does NOT define the
		//    workflow itself (len(sameMatches) == 0) AND there is a unique producer service.
		if len(crossQueueMatches) > 0 {
			seenProd := map[string]bool{}
			for _, w := range crossQueueMatches {
				seenProd[w.service] = true
			}
			if len(seenProd) <= maxWorkflowFanOut {
				for _, prodSvc := range sortedKeys(seenProd) {
					addDep(domain.InferredDepInfo{
						Consumer:     ev.service,
						Producer:     prodSvc,
						OperationKey: opKey,
						Source:       "code:workflow",
						Evidence:     ev.location,
					})
				}
			}
		} else if len(sameMatches) == 0 && len(crossUntypedMatches) > 0 {
			seenProd := map[string]bool{}
			for _, w := range crossUntypedMatches {
				seenProd[w.service] = true
			}
			if len(seenProd) == 1 {
				for _, prodSvc := range sortedKeys(seenProd) {
					addDep(domain.InferredDepInfo{
						Consumer:     ev.service,
						Producer:     prodSvc,
						OperationKey: opKey,
						Source:       "code:workflow",
						Evidence:     ev.location,
					})
				}
			}
		}

		// Single-repo split-entrypoint: preserve caller evidence in SourceCalls() when
		// callerFile != registrationFile without adding self-loop graph edges (addDep drops self-loops
		// from Dependencies while addSourceDep keeps CallSites).
		if len(sameMatches) > 0 {
			callerFile := filePartOfLocation(ev.location)
			for _, w := range sameMatches {
				regFile := filePartOfLocation(w.location)
				if callerFile != "" && regFile != "" && callerFile != regFile {
					addDep(domain.InferredDepInfo{
						Consumer:     ev.service,
						Producer:     w.service,
						OperationKey: opKey,
						Source:       "code:workflow",
						Evidence:     ev.location,
					})
					break
				}
			}
		}
	}
}

func filePartOfLocation(loc string) string {
	if i := strings.LastIndexByte(loc, ':'); i > 0 {
		return loc[:i]
	}
	return loc
}

func resolveWorkflowString(b queueBinding, svcEnvs map[string]string) string {
	if b.dynamic {
		return ""
	}
	if b.literal != "" {
		return strings.TrimSpace(b.literal)
	}
	if b.envVar != "" {
		if v := svcEnvs[strings.ToUpper(strings.TrimSpace(b.envVar))]; v != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Go Temporal & DBOS Extraction (go/ast)
// ---------------------------------------------------------------------------

func (idx *workflowContractIndex) observeGo(svcName, relPath, content string, svcEnvs map[string]string) {
	// Collect package-level string const declarations across sibling Go files so
	// workflow names declared in a separate constants file resolve cleanly.
	if strings.Contains(content, "const") && (strings.Contains(content, `"`) || strings.Contains(content, "`")) {
		fset := token.NewFileSet()
		if file, err := parser.ParseFile(fset, relPath, content, parser.SkipObjectResolution); err == nil {
			idx.recordGoWorkflowConsts(svcName, relPath, file)
		}
	}
	if !strings.Contains(content, "go.temporal.io/sdk") &&
		!strings.Contains(content, "dbos-transact-golang") &&
		!strings.Contains(content, "RegisterWorkflow") {
		return
	}
	idx.pendingGo = append(idx.pendingGo, pendingGoWorkflowFile{
		service: svcName,
		relPath: relPath,
		content: content,
		svcEnvs: svcEnvs,
	})
}

func (idx *workflowContractIndex) recordGoWorkflowConsts(svcName, relPath string, file *ast.File) {
	dir := normalizeRelPath(filepath.Dir(relPath))
	pkgName := ""
	if file.Name != nil {
		pkgName = file.Name.Name
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, ident := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := goStringLitOK(vs.Values[i])
				if !ok || lit == "" {
					continue
				}
				dk := goWorkflowDirConstKey{service: svcName, dir: dir, name: ident.Name}
				if prev, exists := idx.goDirConsts[dk]; exists && prev != lit {
					idx.goDirConsts[dk] = "\x00"
				} else {
					idx.goDirConsts[dk] = lit
				}
				if pkgName != "" && ast.IsExported(ident.Name) {
					pk := goWorkflowPkgConstKey{service: svcName, pkg: pkgName, name: ident.Name}
					if prev, exists := idx.goPkgConsts[pk]; exists && prev != lit {
						idx.goPkgConsts[pk] = "\x00"
					} else {
						idx.goPkgConsts[pk] = lit
					}
					sk := goWorkflowSharedConstKey{pkg: pkgName, name: ident.Name}
					if prev, exists := idx.goSharedPkgConsts[sk]; exists && prev != lit {
						idx.goSharedPkgConsts[sk] = "\x00"
					} else {
						idx.goSharedPkgConsts[sk] = lit
					}
				}
			}
		}
	}
}

type dbosGoWrapper struct {
	service      string
	dir          string
	pkgName      string
	funcName     string
	nameParamIdx int // -1 if none
	fnParamIdx   int // -1 if none
}

func (idx *workflowContractIndex) flushPendingGo() {
	if len(idx.pendingGo) == 0 {
		return
	}
	type parsedPending struct {
		pf          pendingGoWorkflowFile
		fset        *token.FileSet
		file        *ast.File
		dir         string
		pkgName     string
		hasTemporal bool
		hasDBOS     bool
	}
	parsed := make([]parsedPending, 0, len(idx.pendingGo))
	wrappersByDir := map[string]map[string]dbosGoWrapper{} // service+"\x00"+dir -> funcName -> wrapper
	wrappersByPkg := map[string]map[string]dbosGoWrapper{} // service+"\x00"+pkgName -> funcName -> wrapper
	wrappersShared := map[string]map[string]dbosGoWrapper{} // pkgName -> funcName -> wrapper

	for _, pf := range idx.pendingGo {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, pf.relPath, pf.content, 0)
		if err != nil {
			continue
		}
		var hasTemporal, hasDBOS bool
		for _, imp := range file.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(p, "go.temporal.io/sdk") {
				hasTemporal = true
			}
			if strings.Contains(p, "github.com/dbos-inc/dbos-transact-golang") {
				hasDBOS = true
			}
		}
		dir := normalizeRelPath(filepath.Dir(pf.relPath))
		pkgName := ""
		if file.Name != nil {
			pkgName = file.Name.Name
		}
		pp := parsedPending{
			pf: pf, fset: fset, file: file, dir: dir, pkgName: pkgName,
			hasTemporal: hasTemporal, hasDBOS: hasDBOS,
		}
		parsed = append(parsed, pp)

		// Pass 1: discover DBOS workflow registration wrapper functions
		// (e.g., `func RegisterWorkflow[P, R any](ctx ..., name string, fn ...) { dbos.RegisterWorkflow(ctx, fn, dbos.WithWorkflowName(name)) }`).
		if !hasDBOS {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv != nil {
				continue
			}
			paramIdx := goFuncParamIndices(fn)
			if len(paramIdx) == 0 {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := unwrapGoCallFun(call.Fun).(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "RegisterWorkflow" || len(call.Args) < 2 {
					return true
				}
				nameIdx, fnIdx := -1, -1
				if id, ok := ast.Unparen(call.Args[1]).(*ast.Ident); ok {
					if pi, isParam := paramIdx[id.Name]; isParam {
						fnIdx = pi
					}
				}
				for _, opt := range call.Args[2:] {
					if oc, ok := ast.Unparen(opt).(*ast.CallExpr); ok && goCallName(oc) == "WithWorkflowName" && len(oc.Args) == 1 {
						if id, ok := ast.Unparen(oc.Args[0]).(*ast.Ident); ok {
							if pi, isParam := paramIdx[id.Name]; isParam {
								nameIdx = pi
							}
						}
					}
				}
				if nameIdx >= 0 || fnIdx >= 0 {
					w := dbosGoWrapper{
						service:      pf.service,
						dir:          dir,
						pkgName:      pkgName,
						funcName:     fn.Name.Name,
						nameParamIdx: nameIdx,
						fnParamIdx:   fnIdx,
					}
					dk := pf.service + "\x00" + dir
					if wrappersByDir[dk] == nil {
						wrappersByDir[dk] = map[string]dbosGoWrapper{}
					}
					wrappersByDir[dk][fn.Name.Name] = w
					if pkgName != "" && ast.IsExported(fn.Name.Name) {
						pk := pf.service + "\x00" + pkgName
						if wrappersByPkg[pk] == nil {
							wrappersByPkg[pk] = map[string]dbosGoWrapper{}
						}
						wrappersByPkg[pk][fn.Name.Name] = w
						if wrappersShared[pkgName] == nil {
							wrappersShared[pkgName] = map[string]dbosGoWrapper{}
						}
						wrappersShared[pkgName][fn.Name.Name] = w
					}
				}
				return true
			})
		}
	}

	// Pass 2: extract Temporal & DBOS workflow/activity events using sibling consts + discovered wrappers.
	for _, pp := range parsed {
		dk := pp.pf.service + "\x00" + pp.dir
		localWrappers := wrappersByDir[dk]
		importAliasToPkg := map[string]string{}
		for _, imp := range pp.file.Imports {
			rawPath := strings.Trim(imp.Path.Value, `"`)
			if rawPath == "" {
				continue
			}
			base := path.Base(rawPath)
			alias := base
			if imp.Name != nil && imp.Name.Name != "" && imp.Name.Name != "." && imp.Name.Name != "_" {
				alias = imp.Name.Name
			}
			importAliasToPkg[alias] = base
		}
		hasWrapperImport := len(localWrappers) > 0
		if !hasWrapperImport {
			for _, pkgBase := range importAliasToPkg {
				if len(wrappersByPkg[pp.pf.service+"\x00"+pkgBase]) > 0 || len(wrappersShared[pkgBase]) > 0 {
					hasWrapperImport = true
					break
				}
			}
		}
		if !pp.hasTemporal && !pp.hasDBOS && !hasWrapperImport {
			continue
		}
		idx.analyzeGoWorkflowFile(pp.pf.service, pp.pf.relPath, pp.dir, pp.fset, pp.file, pp.pf.svcEnvs, pp.hasTemporal, pp.hasDBOS, importAliasToPkg, localWrappers, wrappersByPkg, wrappersShared)
	}
}

func goFuncParamIndices(fn *ast.FuncDecl) map[string]int {
	if fn == nil || fn.Type == nil || fn.Type.Params == nil {
		return nil
	}
	out := map[string]int{}
	argPos := 0
	for _, field := range fn.Type.Params.List {
		if len(field.Names) == 0 {
			argPos++
			continue
		}
		for _, name := range field.Names {
			if name.Name != "" && name.Name != "_" {
				out[name.Name] = argPos
			}
			argPos++
		}
	}
	return out
}

func unwrapGoCallFun(e ast.Expr) ast.Expr {
	for e != nil {
		e = ast.Unparen(e)
		switch x := e.(type) {
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		default:
			return e
		}
	}
	return nil
}

func (idx *workflowContractIndex) analyzeGoWorkflowFile(
	svcName, relPath, dir string,
	fset *token.FileSet,
	file *ast.File,
	svcEnvs map[string]string,
	hasTemporal, hasDBOS bool,
	importAliasToPkg map[string]string,
	localWrappers map[string]dbosGoWrapper,
	wrappersByPkg map[string]map[string]dbosGoWrapper,
	wrappersShared map[string]map[string]dbosGoWrapper,
) {
	dbosAliases := map[string]bool{}
	for _, imp := range file.Imports {
		p := strings.Trim(imp.Path.Value, `"`)
		if strings.Contains(p, "github.com/dbos-inc/dbos-transact-golang") {
			alias := path.Base(p)
			if imp.Name != nil && imp.Name.Name != "" && imp.Name.Name != "." && imp.Name.Name != "_" {
				alias = imp.Name.Name
			}
			dbosAliases[alias] = true
		}
	}
	isDirectDBOS := func(s *ast.SelectorExpr) bool {
		if id, ok := s.X.(*ast.Ident); ok {
			return dbosAliases[id.Name]
		}
		return false
	}

	strBindings := collectGoQueueBindings(file)
	resolveStr := func(e ast.Expr) string {
		if e == nil {
			return ""
		}
		e = ast.Unparen(e)
		if s := resolveWorkflowString(resolveGoQueueExpr(e, strBindings), svcEnvs); s != "" {
			return s
		}
		switch x := e.(type) {
		case *ast.Ident:
			if v := idx.goDirConsts[goWorkflowDirConstKey{service: svcName, dir: dir, name: x.Name}]; v != "" && v != "\x00" {
				return strings.TrimSpace(v)
			}
		case *ast.SelectorExpr:
			if pkgIdent, ok := x.X.(*ast.Ident); ok {
				pkgName := importAliasToPkg[pkgIdent.Name]
				if pkgName == "" {
					pkgName = pkgIdent.Name
				}
				if v := idx.goPkgConsts[goWorkflowPkgConstKey{service: svcName, pkg: pkgName, name: x.Sel.Name}]; v != "" && v != "\x00" {
					return strings.TrimSpace(v)
				}
				if v := idx.goSharedPkgConsts[goWorkflowSharedConstKey{pkg: pkgName, name: x.Sel.Name}]; v != "" && v != "\x00" {
					return strings.TrimSpace(v)
				}
			}
		}
		return ""
	}
	// Resolve a function ref expression while ignoring bare parameter names of an enclosing wrapper func.
	resolveFuncRef := func(e ast.Expr, params map[string]int) string {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			if _, isParam := params[id.Name]; isParam {
				return ""
			}
		}
		return goFuncRefName(e)
	}

	// Collect exported methods per struct type in this file (for RegisterActivity(&Activities{})).
	structMethods := map[string][]string{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || !ast.IsExported(fn.Name.Name) {
			continue
		}
		recvType := localTypeName(fn.Recv.List[0].Type)
		if recvType != "" {
			structMethods[recvType] = append(structMethods[recvType], fn.Name.Name)
		}
	}

	// Track worker var -> taskQueue (Temporal) and queue var -> queueName (DBOS) and StartWorkflowOptions vars.
	workerQueue := map[string]string{}
	dbosQueue := map[string]string{}
	startOptsQueue := map[string]string{}

	ast.Inspect(file, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) < 1 || len(assign.Rhs) != 1 {
			return true
		}
		lhs, ok := assign.Lhs[0].(*ast.Ident)
		if !ok {
			return true
		}
		switch rhs := ast.Unparen(assign.Rhs[0]).(type) {
		case *ast.CallExpr:
			sel, ok := rhs.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if hasTemporal && sel.Sel.Name == "New" && len(rhs.Args) >= 2 {
				if pkg, ok := sel.X.(*ast.Ident); ok && strings.Contains(strings.ToLower(pkg.Name), "worker") {
					if q := resolveStr(rhs.Args[1]); q != "" {
						workerQueue[lhs.Name] = q
					}
				}
			}
			if hasDBOS && sel.Sel.Name == "NewWorkflowQueue" && len(rhs.Args) >= 2 {
				if q := resolveStr(rhs.Args[1]); q != "" {
					dbosQueue[lhs.Name] = q
				}
			}
		case *ast.CompositeLit:
			if hasTemporal && goCompositeTypeName(rhs.Type) == "StartWorkflowOptions" {
				if expr := goStructFieldExpr(rhs, "TaskQueue"); expr != nil {
					if q := resolveStr(expr); q != "" {
						startOptsQueue[lhs.Name] = q
					}
				}
			}
		}
		return true
	})

	// Also check package-level `var` declarations for StartWorkflowOptions / NewWorkflowQueue.
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, ident := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				if call, ok := ast.Unparen(vs.Values[i]).(*ast.CallExpr); ok && hasDBOS && goCallName(call) == "NewWorkflowQueue" && len(call.Args) >= 2 {
					if q := resolveStr(call.Args[1]); q != "" {
						dbosQueue[ident.Name] = q
					}
				}
			}
		}
	}

	resolveTaskQueueOpt := func(e ast.Expr) string {
		e = ast.Unparen(e)
		if lit, ok := e.(*ast.CompositeLit); ok {
			if expr := goStructFieldExpr(lit, "TaskQueue"); expr != nil {
				return resolveStr(expr)
			}
		}
		if id, ok := e.(*ast.Ident); ok {
			return startOptsQueue[id.Name]
		}
		return ""
	}

	resolveDBOSQueueArg := func(e ast.Expr) string {
		e = ast.Unparen(e)
		if id, ok := e.(*ast.Ident); ok {
			if q := dbosQueue[id.Name]; q != "" {
				return q
			}
		}
		if call, ok := e.(*ast.CallExpr); ok && goCallName(call) == "NewWorkflowQueue" && len(call.Args) >= 2 {
			return resolveStr(call.Args[1])
		}
		return resolveStr(e)
	}

	inspectCalls := func(root ast.Node, enclosingParams map[string]int) {
		ast.Inspect(root, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			line := fset.PositionFor(call.Pos(), false).Line
			loc := fmt.Sprintf("%s:%d", relPath, line)
			fun := unwrapGoCallFun(call.Fun)

			// Check calls to discovered local or imported DBOS workflow registration wrappers:
			// e.g. `RegisterWorkflow(ctx, ConstName, fn)` or `workflows.RegisterWorkflow[P, R](ctx, ConstName, fn)`.
			var matchedWrapper *dbosGoWrapper
			switch f := fun.(type) {
			case *ast.Ident:
				if w, ok := localWrappers[f.Name]; ok {
					matchedWrapper = &w
				}
			case *ast.SelectorExpr:
				if pkgIdent, ok := f.X.(*ast.Ident); ok {
					pkgName := importAliasToPkg[pkgIdent.Name]
					if pkgName == "" {
						pkgName = pkgIdent.Name
					}
					if w, ok := wrappersByPkg[svcName+"\x00"+pkgName][f.Sel.Name]; ok {
						matchedWrapper = &w
					} else if w, ok := wrappersShared[pkgName][f.Sel.Name]; ok {
						matchedWrapper = &w
					}
				}
			}
			if matchedWrapper != nil {
				wfName := ""
				if matchedWrapper.nameParamIdx >= 0 && matchedWrapper.nameParamIdx < len(call.Args) {
					wfName = resolveStr(call.Args[matchedWrapper.nameParamIdx])
				}
				if wfName == "" && matchedWrapper.fnParamIdx >= 0 && matchedWrapper.fnParamIdx < len(call.Args) {
					wfName = resolveFuncRef(call.Args[matchedWrapper.fnParamIdx], enclosingParams)
				}
				if wfName != "" {
					idx.add(workflowEvent{
						service: svcName, engine: "dbos", kind: "WORKFLOW", role: "worker",
						name: wfName, location: loc,
					})
				}
				return true
			}

			sel, ok := fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			method := sel.Sel.Name

			if hasTemporal {
				switch method {
				case "RegisterWorkflow", "RegisterWorkflowWithOptions":
					if len(call.Args) < 1 {
						return true
					}
					tq := ""
					if id, ok := sel.X.(*ast.Ident); ok {
						tq = workerQueue[id.Name]
					}
					wfName := ""
					if method == "RegisterWorkflowWithOptions" && len(call.Args) >= 2 {
						if lit, ok := ast.Unparen(call.Args[1]).(*ast.CompositeLit); ok {
							if nameExpr := goStructFieldExpr(lit, "Name"); nameExpr != nil {
								wfName = resolveStr(nameExpr)
							}
						}
					}
					if wfName == "" {
						wfName = resolveFuncRef(call.Args[0], enclosingParams)
					}
					if wfName != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "temporal", kind: "WORKFLOW", role: "worker",
							name: wfName, queue: tq, location: loc,
						})
					}

				case "RegisterActivity", "RegisterActivityWithOptions":
					if len(call.Args) < 1 {
						return true
					}
					tq := ""
					if id, ok := sel.X.(*ast.Ident); ok {
						tq = workerQueue[id.Name]
					}
					customName := ""
					if method == "RegisterActivityWithOptions" && len(call.Args) >= 2 {
						if lit, ok := ast.Unparen(call.Args[1]).(*ast.CompositeLit); ok {
							if nameExpr := goStructFieldExpr(lit, "Name"); nameExpr != nil {
								customName = resolveStr(nameExpr)
							}
						}
					}
					// Check struct registration: w.RegisterActivity(&Activities{})
					if stType := goStructInstanceType(call.Args[0]); stType != "" && len(structMethods[stType]) > 0 {
						for _, m := range structMethods[stType] {
							name := m
							if customName != "" {
								name = customName + m
							}
							idx.add(workflowEvent{
								service: svcName, engine: "temporal", kind: "ACTIVITY", role: "worker",
								name: name, queue: tq, location: loc,
							})
						}
						return true
					}
					actName := customName
					if actName == "" {
						actName = resolveFuncRef(call.Args[0], enclosingParams)
					}
					if actName != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "temporal", kind: "ACTIVITY", role: "worker",
							name: actName, queue: tq, location: loc,
						})
					}

				case "ExecuteWorkflow":
					if len(call.Args) < 3 {
						return true
					}
					tq := resolveTaskQueueOpt(call.Args[1])
					wfName := resolveStr(call.Args[2])
					if wfName == "" {
						wfName = resolveFuncRef(call.Args[2], enclosingParams)
					}
					if wfName != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "temporal", kind: "WORKFLOW", role: "caller",
							name: wfName, queue: tq, location: loc,
						})
					}

				case "ExecuteActivity", "ExecuteLocalActivity":
					if len(call.Args) < 2 {
						return true
					}
					actName := resolveStr(call.Args[1])
					if actName == "" {
						actName = resolveFuncRef(call.Args[1], enclosingParams)
					}
					if actName != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "temporal", kind: "ACTIVITY", role: "caller",
							name: actName, location: loc,
						})
					}

				case "ExecuteChildWorkflow":
					if len(call.Args) < 2 {
						return true
					}
					wfName := resolveStr(call.Args[1])
					if wfName == "" {
						wfName = resolveFuncRef(call.Args[1], enclosingParams)
					}
					if wfName != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "temporal", kind: "WORKFLOW", role: "caller",
							name: wfName, location: loc,
						})
					}
				}
			}

			if hasDBOS {
				switch method {
				case "RegisterWorkflow":
					if len(call.Args) < 2 {
						return true
					}
					wfName := ""
					hasNameOpt := false
					for _, opt := range call.Args[2:] {
						if oc, ok := ast.Unparen(opt).(*ast.CallExpr); ok && goCallName(oc) == "WithWorkflowName" && len(oc.Args) == 1 {
							hasNameOpt = true
							wfName = resolveStr(oc.Args[0])
						}
					}
					if wfName == "" && !hasNameOpt {
						if !isDirectDBOS(sel) && len(call.Args) >= 3 {
							// Imported wrapper whose body lives outside this service (e.g. pkg/wf.RegisterWorkflow(ctx, name, fn)).
							if name := resolveStr(call.Args[1]); name != "" {
								wfName = name
							} else if _, isCall := ast.Unparen(call.Args[2]).(*ast.CallExpr); !isCall {
								wfName = resolveFuncRef(call.Args[2], enclosingParams)
							}
						}
						if wfName == "" {
							wfName = resolveFuncRef(call.Args[1], enclosingParams)
						}
					}
					if wfName != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "dbos", kind: "WORKFLOW", role: "worker",
							name: wfName, location: loc,
						})
					}

				case "RunWorkflow":
					if len(call.Args) < 2 {
						return true
					}
					wfName := ""
					qName := ""
					for _, opt := range call.Args[2:] {
						if oc, ok := ast.Unparen(opt).(*ast.CallExpr); ok {
							switch goCallName(oc) {
							case "WithQueue":
								if len(oc.Args) == 1 {
									qName = resolveDBOSQueueArg(oc.Args[0])
								}
							case "WithWorkflowName":
								if len(oc.Args) == 1 {
									wfName = resolveStr(oc.Args[0])
								}
							}
						}
					}
					if wfName == "" {
						wfName = resolveStr(call.Args[1])
					}
					if wfName == "" {
						wfName = resolveFuncRef(call.Args[1], enclosingParams)
					}
					if wfName != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
							name: wfName, queue: qName, location: loc,
						})
					}

				case "Enqueue":
					// Form 1: client.Enqueue[T](ctx, dbos.EnqueueOptions{QueueName: ..., WorkflowName: ...})
					if len(call.Args) >= 2 {
						optArg := ast.Unparen(call.Args[1])
						if u, ok := optArg.(*ast.UnaryExpr); ok && u.Op == token.AND {
							optArg = ast.Unparen(u.X)
						}
						if lit, ok := optArg.(*ast.CompositeLit); ok && goCompositeTypeName(lit.Type) == "EnqueueOptions" {
							qName := resolveStr(goStructFieldExpr(lit, "QueueName"))
							wfName := resolveStr(goStructFieldExpr(lit, "WorkflowName"))
							if wfName != "" {
								idx.add(workflowEvent{
									service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
									name: wfName, queue: qName, location: loc,
								})
							}
							return true
						}
					}
					// Form 2: dbos.Enqueue[T](ctx, queue, fnOrName, input, opts...) or dbos.Enqueue[T](ctx, ..., dbos.WithWorkflowName(...))
					wfName := ""
					qName := ""
					for _, opt := range call.Args {
						if oc, ok := ast.Unparen(opt).(*ast.CallExpr); ok {
							switch goCallName(oc) {
							case "WithWorkflowName":
								if len(oc.Args) == 1 {
									wfName = resolveStr(oc.Args[0])
								}
							case "WithQueue":
								if len(oc.Args) == 1 {
									qName = resolveDBOSQueueArg(oc.Args[0])
								}
							}
						}
					}
					if len(call.Args) >= 3 {
						if qName == "" {
							qName = resolveDBOSQueueArg(call.Args[1])
						}
						if wfName == "" {
							wfName = resolveStr(call.Args[2])
						}
						if wfName == "" {
							wfName = resolveFuncRef(call.Args[2], enclosingParams)
						}
					}
					if wfName != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
							name: wfName, queue: qName, location: loc,
						})
					}
				}
			}
			return true
		})
	}

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				inspectCalls(d.Body, goFuncParamIndices(d))
			}
		case *ast.GenDecl:
			inspectCalls(d, nil)
		}
	}
}

func goFuncRefName(e ast.Expr) string {
	e = ast.Unparen(e)
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.IndexExpr:
		return goFuncRefName(x.X)
	case *ast.IndexListExpr:
		return goFuncRefName(x.X)
	}
	return ""
}

func goStructInstanceType(e ast.Expr) string {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = ast.Unparen(u.X)
	}
	if lit, ok := e.(*ast.CompositeLit); ok {
		return goCompositeTypeName(lit.Type)
	}
	return ""
}

// ---------------------------------------------------------------------------
// TS / JS Temporal & DBOS Extraction
// ---------------------------------------------------------------------------

var (
	reJSExportAsyncFn      = regexp.MustCompile(`(?m)^[ \t]*export\s+(?:async\s+)?function\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	reJSExportArrowFn      = regexp.MustCompile(`(?m)^[ \t]*export\s+const\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?::[^=]+)?=\s*(?:async\s+)?\(`)
	reJSNsImport           = regexp.MustCompile(`(?m)^\s*import\s+(?:\*\s+as\s+)?([A-Za-z_][A-Za-z0-9_]*)\s+from\s+['"]([^'"]+)['"]`)
	reJSRequireBind        = regexp.MustCompile(`(?m)\b(?:const|let|var)\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*require\(\s*['"]([^'"]+)['"]\s*\)`)
	reJSTemporalWorker     = regexp.MustCompile(`\bWorker\.create\s*\(`)
	reJSTemporalStart      = regexp.MustCompile(`\.(?:workflow\.(?:start|execute)|start|execute)\s*\(`)
	reJSTemporalChild      = regexp.MustCompile(`\b(?:executeChild|startChild)\s*\(`)
	reJSProxyDestruct      = regexp.MustCompile(`(?:const|let|var)\s*\{\s*([^}]+)\}\s*=\s*proxyActivities\b`)
	reJSProxyVar           = regexp.MustCompile(`(?:const|let|var)\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*proxyActivities\b`)
	reJSWorkflowQueue      = regexp.MustCompile(`(?:const|let|var)\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*new\s+WorkflowQueue\s*\(`)
	reJSDBOSReg            = regexp.MustCompile(`\bDBOS\.registerWorkflow\s*\(`)
	reJSDBOSDecor          = regexp.MustCompile(`@DBOS\.workflow\s*(?:\(([^)]*)\))?\s*(?:(?:public|private|protected|static|async)\s+)*([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	reJSDBOSStart          = regexp.MustCompile(`\bDBOS\.startWorkflow\s*\(`)
	reJSDBOSEnqueue        = regexp.MustCompile(`\.enqueue\s*\(`)
	reJSFieldKeyVal        = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*:\s*`)
)

func (idx *workflowContractIndex) observeJS(svcName, relPath, content string, svcEnvs map[string]string) {
	masked := maskCStyleComments(content)
	// Record exported functions from every JS/TS file so Temporal `Worker.create({ activities })`
	// can resolve `import * as activities from './activities'` even when activities.ts has no SDK import.
	if strings.Contains(masked, "export") {
		var exports []jsExportedFn
		seenExp := map[string]bool{}
		for _, re := range []*regexp.Regexp{reJSExportAsyncFn, reJSExportArrowFn} {
			for _, loc := range re.FindAllStringSubmatchIndex(masked, -1) {
				fnName := masked[loc[2]:loc[3]]
				if !seenExp[fnName] {
					seenExp[fnName] = true
					exports = append(exports, jsExportedFn{
						name:     fnName,
						location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
					})
				}
			}
		}
		if len(exports) > 0 {
			idx.jsExports[normalizeRelPath(relPath)] = exports
		}
	}

	var hasTemporalWorker, hasTemporalClient, hasTemporalWorkflow, hasTemporalActivity, hasDBOS bool
	for _, m := range reJSImportLine.FindAllStringSubmatch(masked, -1) {
		pkg := m[1]
		switch {
		case pkg == "@temporalio/worker" || strings.HasPrefix(pkg, "@temporalio/worker/"):
			hasTemporalWorker = true
		case pkg == "@temporalio/client" || strings.HasPrefix(pkg, "@temporalio/client/"):
			hasTemporalClient = true
		case pkg == "@temporalio/workflow" || strings.HasPrefix(pkg, "@temporalio/workflow/"):
			hasTemporalWorkflow = true
		case pkg == "@temporalio/activity" || strings.HasPrefix(pkg, "@temporalio/activity/"):
			hasTemporalActivity = true
		case pkg == "@dbos-inc/dbos-sdk" || pkg == "@dbos-inc/dbos-client":
			hasDBOS = true
		}
	}
	if !hasTemporalWorker && !hasTemporalClient && !hasTemporalWorkflow && !hasTemporalActivity && !hasDBOS {
		return
	}

	nsImports := map[string]string{}
	for _, m := range reJSNsImport.FindAllStringSubmatch(masked, -1) {
		nsImports[m[1]] = m[2]
	}
	for _, m := range reJSRequireBind.FindAllStringSubmatch(masked, -1) {
		nsImports[m[1]] = m[2]
	}

	bindings := map[string]queueBinding{}
	for _, m := range reJSQueueDecl.FindAllStringSubmatch(masked, -1) {
		b := parseJSQueueExpr(m[2], bindings)
		if prev, exists := bindings[m[1]]; exists && prev != b {
			bindings[m[1]] = queueBinding{dynamic: true}
		} else {
			bindings[m[1]] = b
		}
	}
	resolveStr := func(expr string) string {
		return resolveWorkflowString(parseJSQueueExpr(expr, bindings), svcEnvs)
	}

	// Temporal Worker.create({ taskQueue, workflowsPath, activities })
	if hasTemporalWorker {
		for _, loc := range reJSTemporalWorker.FindAllStringIndex(masked, -1) {
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			if argStr == "" {
				continue
			}
			line := lineOfOffset(masked, loc[0])
			fileLoc := fmt.Sprintf("%s:%d", relPath, line)
			tq := ""
			if vals := extractJSField(argStr, "taskQueue"); len(vals) > 0 {
				tq = resolveStr(vals[0])
			}
			if tq != "" {
				idx.queueHints = append(idx.queueHints, workflowQueueHint{
					service: svcName, engine: "temporal", queue: tq, location: fileLoc,
				})
			}
			actVals := extractJSField(argStr, "activities")
			if len(actVals) == 0 && hasJSShorthandProp(argStr, "activities") {
				actVals = []string{"activities"}
			}
			for _, actsVal := range actVals {
				actsVal = strings.TrimSpace(actsVal)
				if strings.HasPrefix(actsVal, "{") && strings.HasSuffix(actsVal, "}") {
					inner := actsVal[1 : len(actsVal)-1]
					for _, entry := range splitTopLevelArgs(inner) {
						name := strings.TrimSpace(entry)
						if k, _, ok := strings.Cut(name, ":"); ok {
							name = strings.TrimSpace(k)
						}
						if reSimpleIdent.MatchString(name) {
							idx.add(workflowEvent{
								service: svcName, engine: "temporal", kind: "ACTIVITY", role: "worker",
								name: name, queue: tq, location: fileLoc,
							})
						}
					}
				} else if reSimpleIdent.MatchString(actsVal) {
					if impSpec := nsImports[actsVal]; strings.HasPrefix(impSpec, "./") || strings.HasPrefix(impSpec, "../") {
						idx.pendingTSActivities = append(idx.pendingTSActivities, pendingTSActivityImport{
							service:    svcName,
							fromFile:   normalizeRelPath(relPath),
							importSpec: impSpec,
							queue:      tq,
						})
					}
				}
			}
		}
	}

	// Temporal workflow definitions & proxyActivities
	if hasTemporalWorkflow {
		for _, loc := range reJSExportAsyncFn.FindAllStringSubmatchIndex(masked, -1) {
			fnName := masked[loc[2]:loc[3]]
			line := lineOfOffset(masked, loc[0])
			idx.add(workflowEvent{
				service: svcName, engine: "temporal", kind: "WORKFLOW", role: "worker",
				name: fnName, location: fmt.Sprintf("%s:%d", relPath, line),
			})
		}

		// proxyActivities destructured: const { chargeCard, sendEmail: notify } = proxyActivities<...>(...)
		proxiedFns := map[string]string{} // localName -> activityName
		for _, m := range reJSProxyDestruct.FindAllStringSubmatch(masked, -1) {
			for _, item := range strings.Split(m[1], ",") {
				item = strings.TrimSpace(item)
				if orig, alias, ok := strings.Cut(item, ":"); ok {
					orig = strings.TrimSpace(orig)
					alias = strings.TrimSpace(alias)
					if reSimpleIdent.MatchString(alias) && reSimpleIdent.MatchString(orig) {
						proxiedFns[alias] = orig
					}
				} else if reSimpleIdent.MatchString(item) {
					proxiedFns[item] = item
				}
			}
		}
		for localFn, actName := range proxiedFns {
			reCall := regexp.MustCompile(`\b` + regexp.QuoteMeta(localFn) + `\s*\(`)
			for _, loc := range reCall.FindAllStringIndex(masked, -1) {
				line := lineOfOffset(masked, loc[0])
				idx.add(workflowEvent{
					service: svcName, engine: "temporal", kind: "ACTIVITY", role: "caller",
					name: actName, location: fmt.Sprintf("%s:%d", relPath, line),
				})
			}
		}
		// proxyActivities namespace var: const acts = proxyActivities<...>(...); acts.chargeCard(...)
		for _, m := range reJSProxyVar.FindAllStringSubmatch(masked, -1) {
			v := m[1]
			reCall := regexp.MustCompile(`\b` + regexp.QuoteMeta(v) + `\.([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
			for _, loc := range reCall.FindAllStringSubmatchIndex(masked, -1) {
				actName := masked[loc[2]:loc[3]]
				line := lineOfOffset(masked, loc[0])
				idx.add(workflowEvent{
					service: svcName, engine: "temporal", kind: "ACTIVITY", role: "caller",
					name: actName, location: fmt.Sprintf("%s:%d", relPath, line),
				})
			}
		}

		// executeChild / startChild
		for _, loc := range reJSTemporalChild.FindAllStringIndex(masked, -1) {
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			args := splitTopLevelArgs(argStr)
			if len(args) == 0 {
				continue
			}
			wfName := jsWorkflowRefName(args[0], resolveStr)
			tq := ""
			if len(args) >= 2 {
				if vals := extractJSField(args[1], "taskQueue"); len(vals) > 0 {
					tq = resolveStr(vals[0])
				}
			}
			if wfName != "" {
				idx.add(workflowEvent{
					service: svcName, engine: "temporal", kind: "WORKFLOW", role: "caller",
					name: wfName, queue: tq, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
				})
			}
		}
	}

	// Temporal activity definitions (exported functions in files importing @temporalio/activity)
	if hasTemporalActivity {
		for _, loc := range reJSExportAsyncFn.FindAllStringSubmatchIndex(masked, -1) {
			fnName := masked[loc[2]:loc[3]]
			line := lineOfOffset(masked, loc[0])
			idx.add(workflowEvent{
				service: svcName, engine: "temporal", kind: "ACTIVITY", role: "worker",
				name: fnName, location: fmt.Sprintf("%s:%d", relPath, line),
			})
		}
	}

	// Temporal client.workflow.start / execute
	if hasTemporalClient {
		for _, loc := range reJSTemporalStart.FindAllStringIndex(masked, -1) {
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			args := splitTopLevelArgs(argStr)
			if len(args) < 2 {
				continue
			}
			tqVals := extractJSField(args[1], "taskQueue")
			if len(tqVals) == 0 && !strings.Contains(masked[loc[0]:loc[1]], ".workflow.") {
				continue
			}
			tq := ""
			if len(tqVals) > 0 {
				tq = resolveStr(tqVals[0])
			}
			wfName := jsWorkflowRefName(args[0], resolveStr)
			if wfName != "" {
				idx.add(workflowEvent{
					service: svcName, engine: "temporal", kind: "WORKFLOW", role: "caller",
					name: wfName, queue: tq, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
				})
			}
		}
	}

	// DBOS TS/JS
	if hasDBOS {
		queueVars := map[string]string{}
		for _, loc := range reJSWorkflowQueue.FindAllStringSubmatchIndex(masked, -1) {
			v := masked[loc[2]:loc[3]]
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			args := splitTopLevelArgs(argStr)
			if len(args) >= 1 {
				if q := resolveStr(args[0]); q != "" {
					queueVars[v] = q
				}
			}
		}
		resolveQueue := func(expr string) string {
			s := strings.TrimSpace(expr)
			if q := queueVars[s]; q != "" {
				return q
			}
			if idxDot := strings.LastIndexByte(s, '.'); idxDot > 0 {
				if q := queueVars[s[:idxDot]]; q != "" {
					return q
				}
			}
			return resolveStr(s)
		}

		// DBOS.registerWorkflow(fn[, { name }])
		for _, loc := range reJSDBOSReg.FindAllStringIndex(masked, -1) {
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			args := splitTopLevelArgs(argStr)
			if len(args) == 0 {
				continue
			}
			wfName := ""
			if len(args) >= 2 {
				if vals := extractJSField(args[1], "name"); len(vals) > 0 {
					wfName = resolveStr(vals[0])
				}
			}
			if wfName == "" {
				wfName = jsWorkflowRefName(args[0], resolveStr)
			}
			if wfName != "" {
				idx.add(workflowEvent{
					service: svcName, engine: "dbos", kind: "WORKFLOW", role: "worker",
					name: wfName, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
				})
			}
		}

		// @DBOS.workflow([{ name }])
		for _, loc := range reJSDBOSDecor.FindAllStringSubmatchIndex(masked, -1) {
			wfName := ""
			if loc[2] >= 0 {
				optStr := masked[loc[2]:loc[3]]
				if vals := extractJSField(optStr, "name"); len(vals) > 0 {
					wfName = resolveStr(vals[0])
				}
			}
			if wfName == "" {
				wfName = masked[loc[4]:loc[5]]
			}
			if wfName != "" {
				idx.add(workflowEvent{
					service: svcName, engine: "dbos", kind: "WORKFLOW", role: "worker",
					name: wfName, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
				})
			}
		}

		// DBOS.startWorkflow(fnOrObj[, { queueName }])
		for _, loc := range reJSDBOSStart.FindAllStringIndex(masked, -1) {
			argStr, closeIdx := extractBalancedParens(masked, loc[1]-1)
			if closeIdx < 0 {
				continue
			}
			args := splitTopLevelArgs(argStr)
			if len(args) == 0 {
				continue
			}
			qName := ""
			if len(args) >= 2 {
				if vals := extractJSField(args[1], "queueName"); len(vals) > 0 {
					qName = resolveQueue(vals[0])
				}
			}
			wfName := ""
			// Check chained .methodName( after DBOS.startWorkflow(Service)(...) or DBOS.startWorkflow(Service).method(...)
			after := strings.TrimSpace(masked[closeIdx+1:])
			if strings.HasPrefix(after, ".") {
				rest := after[1:]
				end := 0
				for end < len(rest) && (rest[end] == '_' || (rest[end] >= 'a' && rest[end] <= 'z') || (rest[end] >= 'A' && rest[end] <= 'Z') || (rest[end] >= '0' && rest[end] <= '9')) {
					end++
				}
				if end > 0 {
					wfName = rest[:end]
				}
			}
			if wfName == "" {
				wfName = jsWorkflowRefName(args[0], resolveStr)
			}
			if wfName != "" {
				idx.add(workflowEvent{
					service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
					name: wfName, queue: qName, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
				})
			}
		}

		// client.enqueue({ queueName, workflowName })
		for _, loc := range reJSDBOSEnqueue.FindAllStringIndex(masked, -1) {
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			if argStr == "" {
				continue
			}
			wfVals := extractJSField(argStr, "workflowName")
			if len(wfVals) == 0 {
				continue
			}
			wfName := resolveStr(wfVals[0])
			qName := ""
			if qVals := extractJSField(argStr, "queueName"); len(qVals) > 0 {
				qName = resolveQueue(qVals[0])
			}
			if wfName != "" {
				idx.add(workflowEvent{
					service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
					name: wfName, queue: qName, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
				})
			}
		}
	}
}

func extractJSField(objStr, field string) []string {
	var out []string
	for _, loc := range reJSFieldKeyVal.FindAllStringSubmatchIndex(objStr, -1) {
		if objStr[loc[2]:loc[3]] != field {
			continue
		}
		if val := readTopLevelValue(objStr[loc[1]:]); val != "" {
			out = append(out, val)
		}
	}
	return out
}

func hasJSShorthandProp(argStr, prop string) bool {
	s := strings.TrimSpace(argStr)
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return false
	}
	for _, entry := range splitTopLevelArgs(s[1 : len(s)-1]) {
		if strings.TrimSpace(entry) == prop {
			return true
		}
	}
	return false
}

func (idx *workflowContractIndex) flushPendingTSActivities() {
	if len(idx.pendingTSActivities) == 0 || len(idx.jsExports) == 0 {
		return
	}
	exts := []string{"", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", "/index.ts", "/index.tsx", "/index.js", "/index.mjs", "/index.cjs"}
	for _, p := range idx.pendingTSActivities {
		baseDir := path.Dir(p.fromFile)
		spec := p.importSpec
		// Handle TypeScript ESM relative imports that end with .js/.mjs/.cjs pointing to .ts sources.
		stem := spec
		for _, sfx := range []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"} {
			if strings.HasSuffix(stem, sfx) {
				stem = strings.TrimSuffix(stem, sfx)
				break
			}
		}
		candidates := []string{spec}
		if stem != spec {
			candidates = append(candidates, stem)
		}
		var exports []jsExportedFn
		for _, cand := range candidates {
			joined := normalizeRelPath(path.Join(baseDir, cand))
			for _, ext := range exts {
				if fns := idx.jsExports[joined+ext]; len(fns) > 0 {
					exports = fns
					break
				}
			}
			if len(exports) > 0 {
				break
			}
		}
		for _, fn := range exports {
			idx.add(workflowEvent{
				service:  p.service,
				engine:   "temporal",
				kind:     "ACTIVITY",
				role:     "worker",
				name:     fn.name,
				queue:    p.queue,
				location: fn.location,
			})
		}
	}
}

func jsWorkflowRefName(expr string, resolveStr func(string) string) string {
	if s := resolveStr(expr); s != "" {
		return s
	}
	s := strings.TrimSpace(expr)
	if idx := strings.LastIndexByte(s, '.'); idx >= 0 && idx+1 < len(s) {
		s = s[idx+1:]
	}
	if reSimpleIdent.MatchString(s) {
		return s
	}
	return ""
}

// ---------------------------------------------------------------------------
// Python Temporal & DBOS Extraction
// ---------------------------------------------------------------------------

var (
	rePyTemporalWfDefn   = regexp.MustCompile(`(?m)^[ \t]*@workflow\.defn(?:\(([^)]*)\))?[ \t]*\n(?:[ \t]*@[^\n]+\n)*[ \t]*class\s+([A-Za-z_][A-Za-z0-9_]*)`)
	rePyTemporalActDefn  = regexp.MustCompile(`(?m)^[ \t]*@activity\.defn(?:\(([^)]*)\))?[ \t]*\n(?:[ \t]*@[^\n]+\n)*[ \t]*(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)`)
	rePyTemporalWorker   = regexp.MustCompile(`\bWorker\s*\(`)
	rePyTemporalCall     = regexp.MustCompile(`\.(execute_workflow|start_workflow|execute_activity|execute_activity_method|execute_child_workflow)\s*\(`)
	rePyDBOSWfDefn       = regexp.MustCompile(`(?m)^[ \t]*@DBOS\.workflow(?:\(([^)]*)\))?[ \t]*\n(?:[ \t]*@[^\n]+\n)*[ \t]*(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)`)
	rePyDBOSQueueDecl    = regexp.MustCompile(`(?m)^[ \t]*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(?:dbos\.)?Queue\s*\(`)
	rePyDBOSCall         = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\.(enqueue|start_workflow)\s*\(`)
	rePyDictStrKeyVal    = regexp.MustCompile(`['"]([A-Za-z_][A-Za-z0-9_]*)['"]\s*:\s*`)
)

func (idx *workflowContractIndex) observePython(svcName, relPath string, py pythonSource) {
	svcEnvs := idx.serviceEnvs[svcName]
	masked := py.masked
	hasTemporal := py.imports["temporalio"]
	hasDBOS := py.imports["dbos"]
	if !hasTemporal && !hasDBOS {
		return
	}

	bindings := map[string]queueBinding{}
	for _, m := range rePyQueueAssign.FindAllStringSubmatch(masked, -1) {
		b := parsePythonQueueExpr(m[2], bindings)
		if prev, exists := bindings[m[1]]; exists && prev != b {
			bindings[m[1]] = queueBinding{dynamic: true}
		} else {
			bindings[m[1]] = b
		}
	}
	resolveStr := func(expr string) string {
		return resolveWorkflowString(parsePythonQueueExpr(expr, bindings), svcEnvs)
	}

	if hasTemporal {
		for _, loc := range rePyTemporalWfDefn.FindAllStringSubmatchIndex(masked, -1) {
			name := ""
			if loc[2] >= 0 {
				_, kw := splitPythonKwArgs(splitTopLevelArgs(masked[loc[2]:loc[3]]))
				if n := kw["name"]; n != "" {
					name = resolveStr(n)
				}
			}
			if name == "" {
				name = masked[loc[4]:loc[5]]
			}
			idx.add(workflowEvent{
				service: svcName, engine: "temporal", kind: "WORKFLOW", role: "worker",
				name: name, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
			})
		}

		for _, loc := range rePyTemporalActDefn.FindAllStringSubmatchIndex(masked, -1) {
			name := ""
			if loc[2] >= 0 {
				_, kw := splitPythonKwArgs(splitTopLevelArgs(masked[loc[2]:loc[3]]))
				if n := kw["name"]; n != "" {
					name = resolveStr(n)
				}
			}
			if name == "" {
				name = masked[loc[4]:loc[5]]
			}
			idx.add(workflowEvent{
				service: svcName, engine: "temporal", kind: "ACTIVITY", role: "worker",
				name: name, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
			})
		}

		for _, loc := range rePyTemporalWorker.FindAllStringIndex(masked, -1) {
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			if argStr == "" {
				continue
			}
			pos, kw := splitPythonKwArgs(splitTopLevelArgs(argStr))
			tq := ""
			if v, ok := kw["task_queue"]; ok {
				tq = resolveStr(v)
			} else if len(pos) >= 2 {
				tq = resolveStr(pos[1])
			}
			fileLoc := fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0]))
			opNames := map[string]bool{}
			opKinds := map[string]string{}
			for _, item := range unwrapListExpr(kw["workflows"]) {
				wf := pyWorkflowRefName(item, resolveStr)
				if wf != "" {
					opNames[wf] = true
					opKinds[wf] = "WORKFLOW"
				}
			}
			for _, item := range unwrapListExpr(kw["activities"]) {
				act := pyWorkflowRefName(item, resolveStr)
				if act != "" {
					opNames[act] = true
					opKinds[act] = "ACTIVITY"
				}
			}
			if tq != "" || len(opNames) > 0 {
				idx.queueHints = append(idx.queueHints, workflowQueueHint{
					service: svcName, engine: "temporal", queue: tq, opNames: opNames, opKinds: opKinds, location: fileLoc,
				})
			}
		}

		for _, loc := range rePyTemporalCall.FindAllStringSubmatchIndex(masked, -1) {
			method := masked[loc[2]:loc[3]]
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			if argStr == "" {
				continue
			}
			pos, kw := splitPythonKwArgs(splitTopLevelArgs(argStr))
			if len(pos) == 0 {
				continue
			}
			fileLoc := fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0]))
			tq := resolveStr(kw["task_queue"])

			switch method {
			case "execute_workflow", "start_workflow", "execute_child_workflow":
				wf := pyWorkflowRefName(pos[0], resolveStr)
				if wf != "" {
					idx.add(workflowEvent{
						service: svcName, engine: "temporal", kind: "WORKFLOW", role: "caller",
						name: wf, queue: tq, location: fileLoc,
					})
				}
			case "execute_activity", "execute_activity_method":
				act := pyActivityRefName(pos[0], resolveStr)
				if act != "" {
					idx.add(workflowEvent{
						service: svcName, engine: "temporal", kind: "ACTIVITY", role: "caller",
						name: act, queue: tq, location: fileLoc,
					})
				}
			}
		}
	}

	if hasDBOS {
		queueVars := map[string]string{}
		for _, loc := range rePyDBOSQueueDecl.FindAllStringSubmatchIndex(masked, -1) {
			v := masked[loc[2]:loc[3]]
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			pos, kw := splitPythonKwArgs(splitTopLevelArgs(argStr))
			q := ""
			if n, ok := kw["name"]; ok {
				q = resolveStr(n)
			} else if len(pos) >= 1 {
				q = resolveStr(pos[0])
			}
			if q != "" {
				queueVars[v] = q
			}
		}

		for _, loc := range rePyDBOSWfDefn.FindAllStringSubmatchIndex(masked, -1) {
			name := ""
			if loc[2] >= 0 {
				_, kw := splitPythonKwArgs(splitTopLevelArgs(masked[loc[2]:loc[3]]))
				if n := kw["name"]; n != "" {
					name = resolveStr(n)
				}
			}
			if name == "" {
				name = masked[loc[4]:loc[5]]
			}
			idx.add(workflowEvent{
				service: svcName, engine: "dbos", kind: "WORKFLOW", role: "worker",
				name: name, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
			})
		}

		for _, loc := range rePyDBOSCall.FindAllStringSubmatchIndex(masked, -1) {
			recv := masked[loc[2]:loc[3]]
			method := masked[loc[4]:loc[5]]
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			if argStr == "" {
				continue
			}
			pos, kw := splitPythonKwArgs(splitTopLevelArgs(argStr))
			fileLoc := fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0]))

			switch method {
			case "enqueue":
				// Form 1: queue_var.enqueue(fn, ...)
				if qName, isQueue := queueVars[recv]; isQueue && len(pos) >= 1 {
					wf := pyWorkflowRefName(pos[0], resolveStr)
					if wf != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
							name: wf, queue: qName, location: fileLoc,
						})
					}
					continue
				}
				// Form 2: client.enqueue({"queue_name": ..., "workflow_name": ...})
				wfName, qName := "", ""
				if len(pos) >= 1 && strings.HasPrefix(strings.TrimSpace(pos[0]), "{") {
					wfName = resolveStr(extractPyDictField(pos[0], "workflow_name"))
					qName = resolveStr(extractPyDictField(pos[0], "queue_name"))
				}
				if wfName == "" && kw["workflow_name"] != "" {
					wfName = resolveStr(kw["workflow_name"])
				}
				if qName == "" && kw["queue_name"] != "" {
					qName = resolveStr(kw["queue_name"])
				}
				if wfName != "" {
					idx.add(workflowEvent{
						service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
						name: wfName, queue: qName, location: fileLoc,
					})
				}

			case "start_workflow":
				if recv == "DBOS" && len(pos) >= 1 {
					wf := pyWorkflowRefName(pos[0], resolveStr)
					if wf != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
							name: wf, location: fileLoc,
						})
					}
				}
			}
		}
	}
}

func extractPyDictField(dictStr, key string) string {
	for _, loc := range rePyDictStrKeyVal.FindAllStringSubmatchIndex(dictStr, -1) {
		if dictStr[loc[2]:loc[3]] == key {
			return readTopLevelValue(dictStr[loc[1]:])
		}
	}
	return ""
}

func pyWorkflowRefName(expr string, resolveStr func(string) string) string {
	if s := resolveStr(expr); s != "" {
		return s
	}
	s := strings.TrimSpace(expr)
	// OrderWorkflow.run -> OrderWorkflow
	s = strings.TrimSuffix(s, ".run")
	if idx := strings.LastIndexByte(s, '.'); idx >= 0 && idx+1 < len(s) {
		s = s[idx+1:]
	}
	if reSimpleIdent.MatchString(s) {
		return s
	}
	return ""
}

func pyActivityRefName(expr string, resolveStr func(string) string) string {
	if s := resolveStr(expr); s != "" {
		return s
	}
	s := strings.TrimSpace(expr)
	if idx := strings.LastIndexByte(s, '.'); idx >= 0 && idx+1 < len(s) {
		s = s[idx+1:]
	}
	if reSimpleIdent.MatchString(s) {
		return s
	}
	return ""
}

// ---------------------------------------------------------------------------
// Java Temporal & DBOS Extraction
// ---------------------------------------------------------------------------

var (
	reJavaTemporalWfMethod   = regexp.MustCompile(`@WorkflowMethod\b(?:\s*\(([^)]*)\)\s*|\s+)(?:@[A-Za-z_][A-Za-z0-9_.]*(?:\([^)]*\))?\s+)*(?:(?:public|private|protected|default)\s+)?(?:[A-Za-z0-9_<>,?\[\]\s]+?\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	reJavaTemporalActMethod  = regexp.MustCompile(`@ActivityMethod\b(?:\s*\(([^)]*)\)\s*|\s+)(?:@[A-Za-z_][A-Za-z0-9_.]*(?:\([^)]*\))?\s+)*(?:(?:public|private|protected|default)\s+)?(?:[A-Za-z0-9_<>,?\[\]\s]+?\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	reJavaTemporalNewWorker  = regexp.MustCompile(`\.newWorker\s*\(`)
	reJavaTemporalNewStub    = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*=\s*[A-Za-z_][A-Za-z0-9_.]*\.newWorkflowStub\s*\(`)
	reJavaTemporalSetTQ      = regexp.MustCompile(`\.setTaskQueue\s*\(`)
	reJavaDBOSWfAnnot        = regexp.MustCompile(`@Workflow\b(?:\s*\(([^)]*)\)\s*|\s+)(?:@[A-Za-z_][A-Za-z0-9_.]*(?:\([^)]*\))?\s+)*(?:(?:public|private|protected|static|final|synchronized)\s+)*(?:[A-Za-z0-9_<>,?\[\]\s]+?\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	reJavaDBOSEnqueue        = regexp.MustCompile(`\b(?:DBOS|[A-Za-z_][A-Za-z0-9_]*)\.enqueue\s*\(`)
	reJavaEnqueueOptionsCtor = regexp.MustCompile(`\bnew\s+EnqueueOptions\s*\(`)
)

func (idx *workflowContractIndex) observeJava(svcName, relPath, content string, svcEnvs map[string]string) {
	// The import matcher below requires a contiguous package prefix.
	if !strings.Contains(content, "io.temporal.") && !strings.Contains(content, "dev.dbos.") {
		return
	}
	masked := maskCStyleComments(content)
	var hasTemporal, hasDBOS bool
	for _, m := range reJVMImport.FindAllStringSubmatch(masked, -1) {
		imp := m[1]
		if strings.HasPrefix(imp, "io.temporal.") {
			hasTemporal = true
		}
		if strings.HasPrefix(imp, "dev.dbos.") {
			hasDBOS = true
		}
	}
	if !hasTemporal && !hasDBOS {
		return
	}

	bindings := map[string]queueBinding{}
	for _, m := range reJavaStringDecl.FindAllStringSubmatch(masked, -1) {
		b := parseJVMQueueExpr(m[2], bindings)
		if prev, exists := bindings[m[1]]; exists && prev != b {
			bindings[m[1]] = queueBinding{dynamic: true}
		} else {
			bindings[m[1]] = b
		}
	}
	resolveStr := func(expr string) string {
		return resolveWorkflowString(parseJVMQueueExpr(expr, bindings), svcEnvs)
	}

	if hasTemporal {
		for _, loc := range reJavaTemporalNewWorker.FindAllStringIndex(masked, -1) {
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			args := splitTopLevelArgs(argStr)
			if len(args) >= 1 {
				if tq := resolveStr(args[0]); tq != "" {
					idx.queueHints = append(idx.queueHints, workflowQueueHint{
						service: svcName, engine: "temporal", queue: tq,
						location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
					})
				}
			}
		}

		for _, loc := range reJavaTemporalWfMethod.FindAllStringSubmatchIndex(masked, -1) {
			name := ""
			if loc[2] >= 0 {
				name = parseJavaAnnotNameAttr(masked[loc[2]:loc[3]], resolveStr)
			}
			if name == "" {
				name = masked[loc[4]:loc[5]]
			}
			idx.add(workflowEvent{
				service: svcName, engine: "temporal", kind: "WORKFLOW", role: "worker",
				name: name, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
			})
		}

		for _, loc := range reJavaTemporalActMethod.FindAllStringSubmatchIndex(masked, -1) {
			name := ""
			if loc[2] >= 0 {
				name = parseJavaAnnotNameAttr(masked[loc[2]:loc[3]], resolveStr)
			}
			if name == "" {
				name = masked[loc[4]:loc[5]]
			}
			idx.add(workflowEvent{
				service: svcName, engine: "temporal", kind: "ACTIVITY", role: "worker",
				name: name, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
			})
		}

		// Workflow stub caller: stub = client.newWorkflowStub(OrderWorkflow.class, WorkflowOptions.newBuilder().setTaskQueue("q").build());
		// followed by stub.executeOrder(...) or WorkflowClient.start(stub::executeOrder, ...)
		stubQueue := map[string]string{}
		for _, loc := range reJavaTemporalNewStub.FindAllStringSubmatchIndex(masked, -1) {
			varName := masked[loc[2]:loc[3]]
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			tq := ""
			if tqLoc := reJavaTemporalSetTQ.FindStringIndex(argStr); tqLoc != nil {
				tqArg, _ := extractBalancedParens(argStr, tqLoc[1]-1)
				tq = resolveStr(tqArg)
			}
			stubQueue[varName] = tq
		}
		for stubVar, tq := range stubQueue {
			reStubCall := regexp.MustCompile(`\b` + regexp.QuoteMeta(stubVar) + `(?:\.|::)([A-Za-z_][A-Za-z0-9_]*)\s*(?:\(|,)`)
			for _, loc := range reStubCall.FindAllStringSubmatchIndex(masked, -1) {
				method := masked[loc[2]:loc[3]]
				if method == "equals" || method == "toString" || method == "hashCode" || method == "getClass" {
					continue
				}
				idx.add(workflowEvent{
					service: svcName, engine: "temporal", kind: "WORKFLOW", role: "caller",
					name: method, queue: tq, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
				})
			}
		}
	}

	if hasDBOS {
		for _, loc := range reJavaDBOSWfAnnot.FindAllStringSubmatchIndex(masked, -1) {
			name := ""
			if loc[2] >= 0 {
				name = parseJavaAnnotNameAttr(masked[loc[2]:loc[3]], resolveStr)
			}
			if name == "" {
				name = masked[loc[4]:loc[5]]
			}
			idx.add(workflowEvent{
				service: svcName, engine: "dbos", kind: "WORKFLOW", role: "worker",
				name: name, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
			})
		}

		for _, loc := range reJavaDBOSEnqueue.FindAllStringIndex(masked, -1) {
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			if argStr == "" {
				continue
			}
			args := splitTopLevelArgs(argStr)
			wfName, qName := "", ""
			// Form 1: client.enqueue(new EnqueueOptions(workflowName, queueName)..., args)
			if len(args) >= 1 {
				if optLoc := reJavaEnqueueOptionsCtor.FindStringIndex(args[0]); optLoc != nil {
					optArgsStr, _ := extractBalancedParens(args[0], optLoc[1]-1)
					optArgs := splitTopLevelArgs(optArgsStr)
					if len(optArgs) >= 2 {
						wfName = resolveStr(optArgs[0])
						qName = resolveStr(optArgs[1])
					}
				}
			}
			// Form 2: DBOS.enqueue(queueName, workflowName, ...) or client.enqueue(queueName, workflowName, ...)
			if wfName == "" && len(args) >= 2 {
				qName = resolveStr(args[0])
				wfName = resolveStr(args[1])
			}
			if wfName != "" {
				idx.add(workflowEvent{
					service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
					name: wfName, queue: qName, location: fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0])),
				})
			}
		}
	}
}

func parseJavaAnnotNameAttr(argStr string, resolveStr func(string) string) string {
	for _, arg := range splitTopLevelArgs(argStr) {
		if k, v, ok := splitKwArg(arg); ok && k == "name" {
			return resolveStr(v)
		}
	}
	return ""
}
