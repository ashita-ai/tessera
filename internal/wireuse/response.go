package wireuse

import (
	"go/ast"
	"go/token"
	"strings"
)

// responseRequests links a JSON decoder to a local request construction
// site. The URL and service identity need independent discovery evidence.
func (s *source) responseRequests(decl ast.Decl) map[*ast.CallExpr]string {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok || fn.Body == nil || s.httpAlias == "" || s.jsonAlias == "" {
		return nil
	}
	flow := responseFlow{s, fn.Body.Pos(), make(map[*ast.Object]bool)}
	var decodes []*ast.CallExpr
	var closureEnd token.Pos
	for n := range ast.Preorder(fn.Body) {
		switch x := n.(type) {
		case *ast.FuncLit:
			// A closure can modify captured variables, but never follow its
			// own decoders back into the enclosing function.
			closureEnd = max(closureEnd, x.End())
		case *ast.CallExpr:
			if _, kind := s.codec(x); kind == "JSON decode" {
				if x.Pos() >= closureEnd {
					decodes = append(decodes, x)
				}
			} else if !flow.readerCall(x) && requestArg(x) == nil {
				flow.aliases(x.Args)
			}
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if obj := rootObject(lhs); obj != nil && obj.Decl != x {
					flow.changed[obj] = true
				}
			}
			flow.aliases(x.Rhs)
		case *ast.ValueSpec:
			flow.aliases(x.Values)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				flow.changed[rootObject(x.X)] = true
			}
		case *ast.IncDecStmt:
			flow.changed[rootObject(x.X)] = true
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				flow.changed[rootObject(x.Key)] = true
				flow.changed[rootObject(x.Value)] = true
			}
		}
	}
	var sites map[*ast.CallExpr]string
	for _, call := range decodes {
		if request := flow.request(call); request != nil {
			if sites == nil {
				sites = map[*ast.CallExpr]string{}
			}
			sites[call] = s.location(request)
		}
	}
	return sites
}

type responseFlow struct {
	*source
	start   token.Pos
	changed map[*ast.Object]bool
}

func rootObject(x ast.Expr) *ast.Object {
	for {
		switch expr := ast.Unparen(x).(type) {
		case *ast.Ident:
			return expr.Obj
		case *ast.SelectorExpr:
			x = expr.X
		case *ast.StarExpr:
			x = expr.X
		case *ast.IndexExpr:
			x = expr.X
		case *ast.SliceExpr:
			x = expr.X
		default:
			return nil
		}
	}
}

// Do not claim an origin if there is a second reference that could
// independently replace the request URL, response body or decoded bytes.
func (f responseFlow) aliases(values []ast.Expr) {
	for _, value := range values {
		switch x := ast.Unparen(value).(type) {
		case *ast.Ident, *ast.SliceExpr:
			f.changed[rootObject(value)] = true
		case *ast.SelectorExpr:
			if x.Sel.Name == "Body" || x.Sel.Name == "URL" {
				f.changed[rootObject(value)] = true
			}
		}
	}
}

// Require the first object of a local two-result call. Resolving through
// ast.Object keeps an inner declaration distinct from a shadowed outer one.
func (f responseFlow) origin(x ast.Expr) *ast.CallExpr {
	id, ok := ast.Unparen(x).(*ast.Ident)
	if !ok || id.Obj == nil || f.changed[id.Obj] {
		return nil
	}
	return twoResultCall(id, f.start)
}

func twoResultCall(id *ast.Ident, start token.Pos) *ast.CallExpr {
	var rhs ast.Expr
	switch d := id.Obj.Decl.(type) {
	case *ast.AssignStmt:
		if d.Tok == token.DEFINE && len(d.Lhs) == 2 && len(d.Rhs) == 1 && rootObject(d.Lhs[0]) == id.Obj {
			rhs = d.Rhs[0]
		}
	case *ast.ValueSpec:
		if len(d.Names) == 2 && len(d.Values) == 1 && d.Names[0].Obj == id.Obj {
			rhs = d.Values[0]
		}
	}
	call, ok := ast.Unparen(rhs).(*ast.CallExpr)
	if !ok || call.Pos() <= start || call.End() >= id.Pos() {
		return nil
	}
	return call
}

func packageMember(x ast.Expr, alias string) string {
	if sel, ok := x.(*ast.SelectorExpr); ok {
		if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil && id.Name == alias {
			return sel.Sel.Name
		}
	}
	return ""
}

// Passing the request, response or byte slice to an unknown function
// can change it in place. Allow only the calls in the observed chain
// and simple built-in length checks.
func (f responseFlow) readerCall(call *ast.CallExpr) bool {
	if id, ok := call.Fun.(*ast.Ident); ok && id.Obj == nil {
		return id.Name == "len" || id.Name == "cap"
	}
	switch packageMember(call.Fun, f.ioAlias) {
	case "ReadAll", "LimitReader":
		return true
	}
	return packageMember(call.Fun, f.jsonAlias) == "NewDecoder"
}

func requestArg(do *ast.CallExpr) ast.Expr {
	if sel, ok := do.Fun.(*ast.SelectorExpr); ok {
		switch {
		case sel.Sel.Name == "Do" && len(do.Args) == 1:
			return do.Args[0]
		case sel.Sel.Name == "do" && len(do.Args) == 2:
			return do.Args[1]
		}
	}
	return nil
}

// The caller has established encoding/json.Unmarshal or NewDecoder.Decode.
func (f responseFlow) request(decode *ast.CallExpr) *ast.CallExpr {
	var reader ast.Expr
	if read, ok := f.strict[decode]; ok {
		reader = read.reader
	} else if len(decode.Args) == 2 && packageMember(decode.Fun, f.jsonAlias) == "Unmarshal" {
		read := f.origin(decode.Args[0])
		if read == nil || packageMember(read.Fun, f.ioAlias) != "ReadAll" || len(read.Args) != 1 {
			return nil
		}
		reader = read.Args[0]
	} else if sel, ok := decode.Fun.(*ast.SelectorExpr); ok && len(decode.Args) == 1 {
		if ctor, ok := sel.X.(*ast.CallExpr); ok && len(ctor.Args) == 1 {
			reader = ctor.Args[0]
		}
	}
	if limit, ok := ast.Unparen(reader).(*ast.CallExpr); ok && packageMember(limit.Fun, f.ioAlias) == "LimitReader" && len(limit.Args) == 2 {
		reader = limit.Args[0]
	}
	body, ok := ast.Unparen(reader).(*ast.SelectorExpr)
	if !ok || body.Sel.Name != "Body" {
		return nil
	}
	do := f.origin(body.X)
	if do == nil {
		return nil
	}
	arg := requestArg(do)
	if arg == nil || len(do.Args) == 2 && f.constructor(do.Args[0]) != nil {
		return nil
	}
	return f.constructor(arg)
}

func (f responseFlow) constructor(arg ast.Expr) *ast.CallExpr {
	req := f.origin(arg)
	if req == nil {
		return nil
	}
	name := packageMember(req.Fun, f.httpAlias)
	if name == "NewRequest" && len(req.Args) == 3 || name == "NewRequestWithContext" && len(req.Args) == 4 {
		return req
	}
	// A local request factory can add headers or authorization. Require
	// an explicit net/http verb as well as the receiver method.
	if factory, ok := req.Fun.(*ast.SelectorExpr); ok && factory.Sel.Name == "newRequest" && len(req.Args) == 4 && strings.HasPrefix(packageMember(req.Args[1], f.httpAlias), "Method") {
		return req
	}
	return nil
}
