package discovery

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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

type workflowContractIndex struct {
	events      []workflowEvent
	queueHints  []workflowQueueHint
	serviceEnvs map[string]map[string]string
}

func newWorkflowContractIndex(svcs map[string]*serviceRecord) *workflowContractIndex {
	idx := &workflowContractIndex{
		serviceEnvs: map[string]map[string]string{},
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
	case ".py":
		idx.observePython(svcName, relPath, content, svcEnvs)
	case ".java":
		if !javaApplicationSource(relPath) {
			return
		}
		idx.observeJava(svcName, relPath, content, svcEnvs)
	}
}

func (idx *workflowContractIndex) resolve(signalsBySvc map[string]*codeSignals, res *AutoDetectResult, addDep func(domain.InferredDepInfo)) {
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
		var crossMatches []workflowEvent
		var sameMatches []workflowEvent
		for _, w := range candidates {
			if ev.queue != "" && w.queue != "" && ev.queue != w.queue {
				continue
			}
			if w.service != ev.service {
				crossMatches = append(crossMatches, w)
			} else {
				sameMatches = append(sameMatches, w)
			}
		}

		// Emit cross-service edges (deduplicated by producer service, capped fan-out).
		if len(crossMatches) > 0 {
			seenProd := map[string]bool{}
			for _, w := range crossMatches {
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
	if !strings.Contains(content, "go.temporal.io/sdk") &&
		!strings.Contains(content, "dbos-transact-golang") {
		return
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, content, 0)
	if err != nil {
		return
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
	if !hasTemporal && !hasDBOS {
		return
	}

	strBindings := collectGoQueueBindings(file)
	resolveStr := func(e ast.Expr) string {
		return resolveWorkflowString(resolveGoQueueExpr(e, strBindings), svcEnvs)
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

	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		method := sel.Sel.Name
		line := fset.PositionFor(call.Pos(), false).Line
		loc := fmt.Sprintf("%s:%d", relPath, line)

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
					wfName = goFuncRefName(call.Args[0])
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
					actName = goFuncRefName(call.Args[0])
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
					wfName = goFuncRefName(call.Args[2])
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
					actName = goFuncRefName(call.Args[1])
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
					wfName = goFuncRefName(call.Args[1])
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
				for _, opt := range call.Args[2:] {
					if oc, ok := ast.Unparen(opt).(*ast.CallExpr); ok && goCallName(oc) == "WithWorkflowName" && len(oc.Args) == 1 {
						wfName = resolveStr(oc.Args[0])
					}
				}
				if wfName == "" {
					wfName = goFuncRefName(call.Args[1])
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
				wfName := resolveStr(call.Args[1])
				if wfName == "" {
					wfName = goFuncRefName(call.Args[1])
				}
				qName := ""
				for _, opt := range call.Args[2:] {
					if oc, ok := ast.Unparen(opt).(*ast.CallExpr); ok && goCallName(oc) == "WithQueue" && len(oc.Args) == 1 {
						qName = resolveDBOSQueueArg(oc.Args[0])
					}
				}
				if wfName != "" {
					idx.add(workflowEvent{
						service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
						name: wfName, queue: qName, location: loc,
					})
				}

			case "Enqueue":
				// Form 1: dbos.Enqueue(ctx, queue, fn, input, ...)
				// Form 2: client.Enqueue(ctx, dbos.EnqueueOptions{QueueName: ..., WorkflowName: ...})
				if len(call.Args) >= 2 {
					if lit, ok := ast.Unparen(call.Args[1]).(*ast.CompositeLit); ok && goCompositeTypeName(lit.Type) == "EnqueueOptions" {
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
				if len(call.Args) >= 3 {
					qName := resolveDBOSQueueArg(call.Args[1])
					wfName := resolveStr(call.Args[2])
					if wfName == "" {
						wfName = goFuncRefName(call.Args[2])
					}
					if wfName != "" {
						idx.add(workflowEvent{
							service: svcName, engine: "dbos", kind: "WORKFLOW", role: "caller",
							name: wfName, queue: qName, location: loc,
						})
					}
				}
			}
		}
		return true
	})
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
			for _, actsVal := range extractJSField(argStr, "activities") {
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

func (idx *workflowContractIndex) observePython(svcName, relPath, content string, svcEnvs map[string]string) {
	masked := maskPythonCommentsAndDocstrings(content)
	hasTemporal := hasPyImport(masked, "temporalio")
	hasDBOS := hasPyImport(masked, "dbos")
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
	reJavaTemporalWfMethod   = regexp.MustCompile(`@WorkflowMethod(?:\s*\(([^)]*)\))?\s*(?:(?:public|private|protected|default)\s+)?(?:[A-Za-z0-9_<>,?\[\]\s]+?\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	reJavaTemporalActMethod  = regexp.MustCompile(`@ActivityMethod(?:\s*\(([^)]*)\))?\s*(?:(?:public|private|protected|default)\s+)?(?:[A-Za-z0-9_<>,?\[\]\s]+?\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	reJavaTemporalNewWorker  = regexp.MustCompile(`\.newWorker\s*\(`)
	reJavaTemporalNewStub    = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*=\s*[A-Za-z_][A-Za-z0-9_.]*\.newWorkflowStub\s*\(`)
	reJavaTemporalSetTQ      = regexp.MustCompile(`\.setTaskQueue\s*\(`)
	reJavaDBOSWfAnnot        = regexp.MustCompile(`@Workflow(?:\s*\(([^)]*)\))?\s*(?:(?:public|private|protected|static)\s+)*(?:[A-Za-z0-9_<>,?\[\]\s]+?\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	reJavaDBOSEnqueue        = regexp.MustCompile(`\b(?:DBOS|[A-Za-z_][A-Za-z0-9_]*)\.enqueue\s*\(`)
	reJavaEnqueueOptionsCtor = regexp.MustCompile(`\bnew\s+EnqueueOptions\s*\(`)
)

func (idx *workflowContractIndex) observeJava(svcName, relPath, content string, svcEnvs map[string]string) {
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
