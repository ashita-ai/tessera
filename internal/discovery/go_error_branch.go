package discovery

import (
	"go/ast"
	"go/token"
	"io/fs"
	"net/http"
	"regexp"
	"strconv"

	"github.com/ashita-ai/tessera/internal/domain"
)

// GoErrorBranch is a syntactic error-to-status branch, not proof of
// enforcement. In particular writeError may ignore its status argument.
// Keep arbitrary strings, messages, and response values out of evidence.
type GoErrorBranch struct {
	Error      string `json:"error_symbol"`
	Status     int    `json:"status_argument"`
	Writer     string `json:"writer"`
	Line       int    `json:"line"`
	StatusLine int    `json:"status_line"`
}

type GoHandlerChecks struct {
	Handler  HandlerSpan     `json:"handler"`
	Branches []GoErrorBranch `json:"branches"`
}

// GoRouteChecks shares the bounded registration walk with GoRouteSpans.
// A missing key means the handler could not be inspected. Preserve empty
// sets so a diff can distinguish lost coverage from a changed branch.
func GoRouteChecks(tree fs.FS, locations []string) (map[string]HandlerSpan, map[string]GoHandlerChecks) {
	handlers := make(map[HandlerSpan][]GoErrorBranch)
	spans := goRouteSpans(tree, locations, handlers, nil)
	checks := make(map[string]GoHandlerChecks)
	for loc, span := range spans {
		if list, ok := handlers[span]; ok {
			checks[loc] = GoHandlerChecks{Handler: span, Branches: list}
		}
	}
	return spans, checks
}

func goErrorBranches(set *token.FileSet, fn *ast.FuncDecl, factory bool, imports map[string]string) ([]GoErrorBranch, bool) {
	body, signature := httpHandlerBody(fn, factory)
	if body == nil {
		return nil, false
	}
	writer := httpHandlerWriter(signature, imports)
	if writer == nil {
		return nil, false
	}
	var out []GoErrorBranch
	add := func(cond ast.Expr, stmts []ast.Stmt) {
		if len(stmts) != 2 {
			return
		}
		ret, ok := stmts[1].(*ast.ReturnStmt)
		if !ok || len(ret.Results) > 0 {
			return
		}
		call, ok := ast.Unparen(cond).(*ast.CallExpr)
		if !ok || len(call.Args) != 2 || !fromPackage(call.Fun, imports, "errors", "Is") {
			return
		}
		if _, ok := call.Args[0].(*ast.Ident); !ok {
			return
		}
		name := goErrorSymbol(call.Args[1], imports)
		if name == "" {
			return
		}
		status, kind := goBranchStatus(stmts[0], writer, imports)
		if status < 400 || status >= 600 {
			return
		}
		out = append(out, GoErrorBranch{
			Error: name, Status: status, Writer: kind,
			Line:       set.PositionFor(cond.Pos(), false).Line,
			StatusLine: set.PositionFor(stmts[0].Pos(), false).Line,
		})
	}
	for _, stmt := range body.List {
		switch s := stmt.(type) {
		case *ast.IfStmt:
			add(s.Cond, s.Body.List)
		case *ast.SwitchStmt:
			if s.Tag != nil {
				continue
			}
			for _, item := range s.Body.List {
				clause, ok := item.(*ast.CaseClause)
				if ok && len(clause.List) == 1 {
					add(clause.List[0], clause.Body)
				}
			}
		}
	}
	return out, true
}

func httpHandlerBody(fn *ast.FuncDecl, factory bool) (*ast.BlockStmt, *ast.FuncType) {
	if !factory {
		return fn.Body, fn.Type
	}
	// Only a single, directly returned HTTP closure. Other closures may
	// run after the handler or belong to a different operation.
	if fn.Body == nil || len(fn.Body.List) != 1 {
		return nil, nil
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil, nil
	}
	lit, ok := ret.Results[0].(*ast.FuncLit)
	if !ok {
		return nil, nil
	}
	return lit.Body, lit.Type
}

func httpHandlerWriter(signature *ast.FuncType, imports map[string]string) *ast.Object {
	params := signature.Params.List
	if len(params) != 2 || signature.Results.NumFields() != 0 || len(params[0].Names) != 1 ||
		!fromPackage(params[0].Type, imports, "net/http", "ResponseWriter") {
		return nil
	}
	req, ok := params[1].Type.(*ast.StarExpr)
	if !ok || !fromPackage(req.X, imports, "net/http", "Request") {
		return nil
	}
	return params[0].Names[0].Obj
}

var (
	errorSymbol  = regexp.MustCompile(`^Err[A-Z][A-Za-z0-9_]{0,93}$`)
	errorPackage = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,47}$`)
)

func goErrorSymbol(x ast.Expr, imports map[string]string) string {
	switch expr := x.(type) {
	case *ast.Ident:
		if expr.Obj == nil && errorSymbol.MatchString(expr.Name) {
			return expr.Name
		}
	case *ast.SelectorExpr:
		if pkg, ok := expr.X.(*ast.Ident); ok && pkg.Obj == nil && imports[pkg.Name] != "" &&
			errorPackage.MatchString(pkg.Name) && errorSymbol.MatchString(expr.Sel.Name) {
			return pkg.Name + "." + expr.Sel.Name
		}
	}
	return ""
}

func goBranchStatus(stmt ast.Stmt, writer *ast.Object, imports map[string]string) (int, string) {
	expr, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return 0, ""
	}
	call, ok := expr.X.(*ast.CallExpr)
	if !ok {
		return 0, ""
	}
	isWriter := func(x ast.Expr) bool { id, ok := x.(*ast.Ident); return ok && id.Obj == writer }
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "WriteHeader" && isWriter(sel.X) && len(call.Args) == 1 {
		return errorStatus(call.Args[0], imports), "WriteHeader"
	}
	if len(call.Args) >= 2 && isWriter(call.Args[0]) {
		if len(call.Args) == 3 && fromPackage(call.Fun, imports, "net/http", "Error") {
			return errorStatus(call.Args[2], imports), "http.Error"
		}
		if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "writeError" && localFunction(fn) {
			return errorStatus(call.Args[1], imports), "writeError"
		}
	}
	return 0, ""
}

var errorStatuses = map[string]int{
	"StatusBadRequest":                    http.StatusBadRequest,
	"StatusUnauthorized":                  http.StatusUnauthorized,
	"StatusPaymentRequired":               http.StatusPaymentRequired,
	"StatusForbidden":                     http.StatusForbidden,
	"StatusNotFound":                      http.StatusNotFound,
	"StatusMethodNotAllowed":              http.StatusMethodNotAllowed,
	"StatusNotAcceptable":                 http.StatusNotAcceptable,
	"StatusProxyAuthRequired":             http.StatusProxyAuthRequired,
	"StatusRequestTimeout":                http.StatusRequestTimeout,
	"StatusConflict":                      http.StatusConflict,
	"StatusGone":                          http.StatusGone,
	"StatusLengthRequired":                http.StatusLengthRequired,
	"StatusPreconditionFailed":            http.StatusPreconditionFailed,
	"StatusRequestEntityTooLarge":         http.StatusRequestEntityTooLarge,
	"StatusRequestURITooLong":             http.StatusRequestURITooLong,
	"StatusUnsupportedMediaType":          http.StatusUnsupportedMediaType,
	"StatusRequestedRangeNotSatisfiable":  http.StatusRequestedRangeNotSatisfiable,
	"StatusExpectationFailed":             http.StatusExpectationFailed,
	"StatusTeapot":                        http.StatusTeapot,
	"StatusMisdirectedRequest":            http.StatusMisdirectedRequest,
	"StatusUnprocessableEntity":           http.StatusUnprocessableEntity,
	"StatusLocked":                        http.StatusLocked,
	"StatusFailedDependency":              http.StatusFailedDependency,
	"StatusTooEarly":                      http.StatusTooEarly,
	"StatusUpgradeRequired":               http.StatusUpgradeRequired,
	"StatusPreconditionRequired":          http.StatusPreconditionRequired,
	"StatusTooManyRequests":               http.StatusTooManyRequests,
	"StatusRequestHeaderFieldsTooLarge":   http.StatusRequestHeaderFieldsTooLarge,
	"StatusUnavailableForLegalReasons":    http.StatusUnavailableForLegalReasons,
	"StatusInternalServerError":           http.StatusInternalServerError,
	"StatusNotImplemented":                http.StatusNotImplemented,
	"StatusBadGateway":                    http.StatusBadGateway,
	"StatusServiceUnavailable":            http.StatusServiceUnavailable,
	"StatusGatewayTimeout":                http.StatusGatewayTimeout,
	"StatusHTTPVersionNotSupported":       http.StatusHTTPVersionNotSupported,
	"StatusVariantAlsoNegotiates":         http.StatusVariantAlsoNegotiates,
	"StatusInsufficientStorage":           http.StatusInsufficientStorage,
	"StatusLoopDetected":                  http.StatusLoopDetected,
	"StatusNotExtended":                   http.StatusNotExtended,
	"StatusNetworkAuthenticationRequired": http.StatusNetworkAuthenticationRequired,
}

func errorStatus(expr ast.Expr, imports map[string]string) int {
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.INT && len(lit.Value) == 3 {
		n, _ := strconv.Atoi(lit.Value)
		return n
	}
	if sel, ok := expr.(*ast.SelectorExpr); ok && fromPackage(expr, imports, "net/http", sel.Sel.Name) {
		return errorStatuses[sel.Sel.Name]
	}
	return 0
}

// ErrorBranchChange is a change in recognizable source patterns. A
// refactoring or an additional statement can stop matching the pattern
// even when the observable behavior is identical.
type ErrorBranchChange struct {
	ServiceName string                   `json:"service_name"`
	Route       string                   `json:"route"`
	Location    string                   `json:"location"`
	Operation   string                   `json:"operation,omitempty"`
	SpecPath    string                   `json:"spec_path,omitempty"`
	File        string                   `json:"file"`
	Before      *GoErrorBranch           `json:"before,omitempty"`
	After       *GoErrorBranch           `json:"after,omitempty"`
	Callers     []domain.InferredDepInfo `json:"callers,omitempty"`
}

// Only compare the same route and the same resolved handler across both
// trees. Comparing offsets or generalizing a branch to a different route
// creates noise when someone inserts a handler into a large router.
func (base *RouteIndex) ErrorBranchChanges(current *RouteIndex, before, after map[string]GoHandlerChecks) ([]ErrorBranchChange, int) {
	next := map[calledOperation]string{}
	for _, r := range current.routes {
		next[calledOperation{r.ServiceName, r.Route}] = r.Location
	}
	var changes []ErrorBranchChange
	compared := 0
	for _, route := range base.routes {
		left, ok := before[route.Location]
		if !ok {
			continue
		}
		right, ok := after[next[calledOperation{route.ServiceName, route.Route}]]
		if !ok || left.Handler.File != right.Handler.File || left.Handler.Name != right.Handler.Name || left.Handler.Name == "inline" {
			continue
		}
		compared++
		if len(left.Branches)+len(right.Branches) == 0 {
			continue
		}
		// Avoid pairing two tests of the same sentinel in one function.
		bySymbol := func(rows []GoErrorBranch) map[string]*GoErrorBranch {
			out := map[string]*GoErrorBranch{}
			for i, b := range rows {
				if _, ok := out[b.Error]; ok {
					out[b.Error] = nil
				} else {
					out[b.Error] = &rows[i]
				}
			}
			return out
		}
		a, b := bySymbol(left.Branches), bySymbol(right.Branches)
		add := func(old, new *GoErrorBranch) {
			changes = append(changes, ErrorBranchChange{
				ServiceName: route.ServiceName, Route: route.Route, Location: route.Location, Operation: route.Operation,
				SpecPath: route.SpecPath, File: left.Handler.File, Before: old, After: new, Callers: route.Callers,
			})
		}
		for _, old := range left.Branches {
			now, exists := b[old.Error]
			if prev := a[old.Error]; prev != nil && (!exists || now != nil && now.Status != old.Status) {
				add(prev, now)
			}
		}
		for _, now := range right.Branches {
			if _, exists := a[now.Error]; !exists && b[now.Error] != nil {
				add(nil, b[now.Error])
			}
		}
	}
	return changes, compared
}
