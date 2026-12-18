package wireuse

import (
	"go/ast"
	"go/token"
	"path"
)

// HandlerCall is a lead until the helper's declaration and both argument
// positions have been checked. Never publish a mere name match.
type HandlerCall struct {
	Name                      string
	Line                      int
	pkg, location             string
	requestParam, targetParam int
	Target                    string
}

// HandlerCalls looks for one local function receiving the request and an
// addressable package-local destination. Shadowed functions do not count.
func HandlerCalls(set *token.FileSet, file *ast.File) []HandlerCall {
	s := source{lookup: &lookup{}, fs: set, path: set.PositionFor(file.Pos(), false).Filename, scope: file.Scope, local: true}
	s.readImports(file)
	if s.httpAlias == "" {
		return nil
	}
	var calls []HandlerCall
	for node := range ast.Preorder(file) {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			continue
		}
		fn, ok := call.Fun.(*ast.Ident)
		if !ok || fn.Obj != nil && fn.Obj.Kind != ast.Fun {
			continue
		}
		var requestParam int
		for i, arg := range call.Args {
			if s.isRequest(arg) {
				if requestParam != 0 {
					requestParam = 0
					break
				}
				requestParam = i + 1
			}
		}
		if requestParam == 0 {
			continue
		}
		for i, arg := range call.Args {
			if i+1 == requestParam {
				continue
			}
			m := s.codecTarget(arg, "JSON decode")
			if m.dir != path.Dir(s.path) || m.name == "" {
				continue
			}
			calls = append(calls, HandlerCall{
				Name: fn.Name, Line: set.PositionFor(call.Pos(), false).Line,
				pkg: file.Name.Name, location: s.location(call), requestParam: requestParam, targetParam: i, Target: m.name,
			})
		}
	}
	return calls
}

// HandlerHelpers holds declarations from one package directory. Include
// every matching file, even ones without JSON imports, to detect duplicate
// definitions under different build tags.
type HandlerHelpers struct{ defs map[function]forwarding }

func (h *HandlerHelpers) Add(set *token.FileSet, file *ast.File) {
	if h.defs == nil {
		h.defs = map[function]forwarding{}
	}
	s := source{lookup: &lookup{helpers: h.defs}, fs: set, path: set.PositionFor(file.Pos(), false).Filename, pkg: file.Name.Name}
	s.readImports(file)
	s.strict = s.strictDecodes(file)
	s.indexParsedHelpers(file)
}

func (h *HandlerHelpers) Resolve(call HandlerCall) *HandlerDecode {
	f := h.defs[function{call.pkg, call.Name}]
	if f.kind != "JSON decode" || f.index != call.targetParam || f.requestParam != call.requestParam || f.requestParam == 0 {
		return nil
	}
	return &HandlerDecode{
		Type: call.Target, Package: call.pkg, Line: call.Line, Input: "helper",
		Call: call.location, Location: f.location, StrictAt: f.strictAt,
	}
}

func (s *source) decoderRequest(call *ast.CallExpr) *ast.Object {
	body, ok := ast.Unparen(s.decoderInput(call)).(*ast.SelectorExpr)
	if !ok || body.Sel.Name != "Body" || !s.isRequest(body.X) {
		return nil
	}
	return rootObject(body.X)
}
