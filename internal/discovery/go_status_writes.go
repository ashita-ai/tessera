package discovery

import (
	"cmp"
	"go/ast"
	"go/token"
	"io/fs"
	"slices"
	"strings"
)

// GoStatusWrite is a possible HTTP response in a named or inline net/http
// handler. No messages, source text or log values enter the result.
type GoStatusWrite struct {
	File          string `json:"file,omitempty"`
	ForwardedFile string `json:"forwarded_file,omitempty"`
	ErrorSymbol   string `json:"error_symbol,omitempty"`
	Status        int    `json:"status"`
	Line          int    `json:"line"`
	Writer        string `json:"writer"`
	ForwardedAt   int    `json:"forwarded_at,omitempty"`
	ErrorFrom     string `json:"error_from,omitempty"`
	CallLine      int    `json:"call_line,omitempty"`
}

// GoRouteStatusWrites shares handler resolution and its source limits. Sites
// are keyed by registration, with repeated handler spans sharing a slice.
func GoRouteStatusWrites(tree fs.FS, locations []string) (map[string]HandlerSpan, map[string][]GoStatusWrite) {
	bySpan := map[HandlerSpan][]GoStatusWrite{}
	spans := goRouteSpans(tree, locations, nil, bySpan)
	out := map[string][]GoStatusWrite{}
	for loc, span := range spans {
		if sites := bySpan[span]; len(sites) > 0 {
			out[loc] = sites
		}
	}
	return spans, out
}

type statusWriter struct {
	index, line, arity int
}

type statusFile struct {
	set     *token.FileSet
	imports map[string]string
	pkg     string
	dir     *statusDirectory
}

// Resolve helpers only after the entire package has been checked for
// competing definitions. Retain only potential status arguments, never ASTs.
type statusDirectory struct {
	sites   map[HandlerSpan][]statusSite
	helpers map[HandlerSpan]statusWriter
}

type statusSite struct {
	GoStatusWrite
	helper goSpanSymbol
	args   []int
}

func (d *statusDirectory) resolve(decls map[goSpanSymbol]goSpanDecl, out map[HandlerSpan][]GoStatusWrite) {
	for span, sites := range d.sites {
		var writes []GoStatusWrite
		for _, site := range sites {
			w := site.GoStatusWrite
			if site.args != nil {
				target := decls[site.helper].span
				h, ok := d.helpers[target]
				if !ok || len(site.args) != h.arity || site.args[h.index] == 0 {
					continue
				}
				w.Status, w.ForwardedAt = site.args[h.index], h.line
				if target.File != span.File {
					w.ForwardedFile = target.File
				}
			}
			writes = append(writes, w)
		}
		// Prefer server errors on bounded pages. Nested blocks are visited
		// after their parent's statements.
		slices.SortStableFunc(writes, func(a, b GoStatusWrite) int {
			return cmp.Or(cmp.Compare(b.Status/100, a.Status/100), cmp.Compare(a.Line, b.Line))
		})
		out[span] = writes
	}
}

func (f *statusFile) line(n ast.Node) int { return f.set.PositionFor(n.Pos(), false).Line }

func statusObject(x ast.Expr) *ast.Object {
	if id, ok := ast.Unparen(x).(*ast.Ident); ok {
		return id.Obj
	}
	return nil
}

// A response writer or a forwarded status might have been rebound. Skip
// both ordinary assignments and writes through a pointer taken locally.
func statusReassigned(body *ast.BlockStmt, obj *ast.Object) bool {
	if obj == nil {
		return true
	}
	for n := range ast.Preorder(body) {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if statusObject(lhs) == obj {
					return true
				}
			}
		case *ast.RangeStmt:
			if x.Key != nil && statusObject(x.Key) == obj || x.Value != nil && statusObject(x.Value) == obj {
				return true
			}
		case *ast.IncDecStmt:
			if statusObject(x.X) == obj {
				return true
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND && statusObject(x.X) == obj {
				return true
			}
		}
	}
	return false
}

func (f *statusFile) destination(call *ast.CallExpr, w *ast.Object) (ast.Expr, string) {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "WriteHeader" && len(call.Args) == 1 && statusObject(sel.X) == w {
		return call.Args[0], "WriteHeader"
	}
	if len(call.Args) == 3 && fromPackage(call.Fun, f.imports, "net/http", "Error") && statusObject(call.Args[0]) == w {
		return call.Args[2], "http.Error"
	}
	return nil, ""
}

// Accept only a single, top-level forwarding write. A helper named
// writeError might be a logger or might ignore its status argument.
func (f *statusFile) forwarding(fn *ast.FuncDecl) statusWriter {
	if fn.Recv != nil || fn.Body == nil || fn.Type.TypeParams != nil || fn.Type.Results.NumFields() != 0 || len(fn.Type.Params.List) < 2 {
		return statusWriter{}
	}
	params := fn.Type.Params.List
	if len(params[0].Names) != 1 || !fromPackage(params[0].Type, f.imports, "net/http", "ResponseWriter") {
		return statusWriter{}
	}
	w := params[0].Names[0].Obj
	if statusReassigned(fn.Body, w) {
		return statusWriter{}
	}
	out := statusWriter{arity: fn.Type.Params.NumFields()}
	for node := range ast.Preorder(fn.Body) {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			continue
		}
		// Writing the body implicitly commits the status first.
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Write" && statusObject(sel.X) == w && out.line == 0 {
			return statusWriter{}
		}
		value, _ := f.destination(call, w)
		if value == nil {
			continue
		}
		if out.line != 0 {
			return statusWriter{}
		}
		for _, stmt := range fn.Body.List {
			switch stmt.(type) {
			case *ast.ReturnStmt, *ast.BranchStmt:
				return statusWriter{}
			}
			if expr, ok := stmt.(*ast.ExprStmt); ok && expr.X == call {
				out.line = f.line(call)
				break
			}
		}
		if out.line == 0 {
			return statusWriter{}
		}
		index := 0
		for _, param := range params {
			for _, id := range param.Names {
				typ, ok := param.Type.(*ast.Ident)
				if ok && typ.Name == "int" && typ.Obj == nil && id.Obj != nil && id.Obj == statusObject(value) && !statusReassigned(fn.Body, id.Obj) {
					out.index = index
				}
				index++
			}
		}
		if out.index == 0 {
			return statusWriter{}
		}
	}
	return out
}

func (f *statusFile) write(call *ast.CallExpr, w *ast.Object) statusSite {
	code := func(arg ast.Expr) int {
		if n := errorStatus(ast.Unparen(arg), f.imports); n >= 400 && n < 600 {
			return n
		}
		return 0
	}
	if value, writer := f.destination(call, w); value != nil {
		if n := code(value); n != 0 {
			return statusSite{GoStatusWrite: GoStatusWrite{Status: n, Writer: writer, Line: f.line(call)}}
		}
		return statusSite{}
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok || (id.Obj != nil && id.Obj.Kind != ast.Fun) || len(call.Args) < 2 || len(call.Args) > 32 ||
		statusObject(call.Args[0]) != w || !errorPackage.MatchString(id.Name) || f.imports[id.Name] != "" {
		return statusSite{}
	}
	var args []int
	for i, arg := range call.Args {
		if n := code(arg); n != 0 {
			if args == nil {
				args = make([]int, len(call.Args))
			}
			args[i] = n
		}
	}
	if args == nil {
		return statusSite{}
	}
	return statusSite{GoStatusWrite: GoStatusWrite{Writer: id.Name, Line: f.line(call)}, helper: goSpanSymbol{f.pkg, id.Name}, args: args}
}

func (f *statusFile) sentinel(expr ast.Expr) string {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok || len(call.Args) != 2 || !fromPackage(call.Fun, f.imports, "errors", "Is") {
		return ""
	}
	return goErrorSymbol(call.Args[1], f.imports)
}

// Link an immediate error guard only to the call that assigned the
// checked identifier. An earlier call that reused err is not evidence.
func (f *statusFile) checkedCall(cond *ast.IfStmt, prev ast.Stmt) (string, int) {
	test, ok := ast.Unparen(cond.Cond).(*ast.BinaryExpr)
	if !ok || test.Op != token.NEQ {
		return "", 0
	}
	right, ok := test.Y.(*ast.Ident)
	if !ok || right.Name != "nil" || right.Obj != nil {
		return "", 0
	}
	checked := statusObject(test.X)
	if checked == nil || (checked.Name != "err" && !strings.HasSuffix(checked.Name, "Err")) {
		return "", 0
	}
	if cond.Init != nil {
		prev = cond.Init
	}
	assign, ok := prev.(*ast.AssignStmt)
	if !ok || len(assign.Rhs) != 1 || len(assign.Lhs) == 0 || statusObject(assign.Lhs[len(assign.Lhs)-1]) != checked {
		return "", 0
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	if !ok {
		return "", 0
	}
	name := goCallName(call)
	if !errorPackage.MatchString(name) {
		return "", 0
	}
	return name, f.line(call)
}

func (f *statusFile) inspect(span HandlerSpan, typ *ast.FuncType, body *ast.BlockStmt) {
	if body == nil {
		return
	}
	w := httpHandlerWriter(typ, f.imports)
	if w == nil || statusReassigned(body, w) {
		return
	}
	var sites []statusSite
	guards := map[*ast.BlockStmt]GoStatusWrite{}
	cases := map[ast.Stmt]string{}
	ast.Inspect(body, func(node ast.Node) bool {
		var list []ast.Stmt
		var guard GoStatusWrite
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SwitchStmt:
			if n.Tag == nil {
				for _, stmt := range n.Body.List {
					if c, ok := stmt.(*ast.CaseClause); ok && len(c.List) == 1 {
						cases[c] = f.sentinel(c.List[0])
					}
				}
			}
			return true
		case *ast.CaseClause:
			list, guard.ErrorSymbol = n.Body, cases[n]
		case *ast.CommClause:
			list = n.Body
		case *ast.BlockStmt:
			list, guard = n.List, guards[n]
		default:
			return true
		}
		var previous ast.Stmt
		for _, stmt := range list {
			switch s := stmt.(type) {
			case *ast.IfStmt:
				name, line := f.checkedCall(s, previous)
				guards[s.Body] = GoStatusWrite{ErrorFrom: name, CallLine: line, ErrorSymbol: f.sentinel(s.Cond)}
			case *ast.ExprStmt:
				if c, ok := s.X.(*ast.CallExpr); ok {
					write := f.write(c, w)
					if write.Writer != "" {
						write.File = span.File
						write.ErrorSymbol = guard.ErrorSymbol
						write.ErrorFrom, write.CallLine = guard.ErrorFrom, guard.CallLine
						sites = append(sites, write)
					}
				}
			}
			previous = stmt
		}
		return true
	})
	if len(sites) != 0 {
		f.dir.sites[span] = sites
	}
}
