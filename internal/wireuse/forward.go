package wireuse

import (
	"bytes"
	"go/ast"
	"go/parser"
)

type function struct{ pkg, name string }
type forwarding struct {
	index                    int
	requestParam             int // one-based parameter index for a direct request body
	kind, location, strictAt string
}

func declarationName(decl ast.Decl) string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Recv != nil && len(d.Recv.List) == 1 {
			recv := ast.Unparen(d.Recv.List[0].Type)
			if ptr, ok := recv.(*ast.StarExpr); ok {
				recv = ptr.X
			}
			if id, ok := recv.(*ast.Ident); ok {
				return id.Name + "." + d.Name.Name
			}
		}
		return d.Name.Name
	case *ast.GenDecl:
		if len(d.Specs) == 1 {
			if spec, ok := d.Specs[0].(*ast.TypeSpec); ok {
				return spec.Name.Name
			}
		}
	}
	return ""
}

// Recognize one local function hop only when encoding/json is called on
// the actual parameter object. Names like "send" or "decode" prove nothing.
func (s *source) indexHelpers(data []byte) {
	file, err := parser.ParseFile(s.fs, s.path, data, 0)
	if err != nil {
		return
	}
	if bytes.Contains(data, []byte("DisallowUnknownFields")) {
		s.strict = s.strictDecodes(file)
	}
	s.indexParsedHelpers(file)
}

func (s *source) indexParsedHelpers(file *ast.File) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil {
			continue
		}
		key := function{s.pkg, fn.Name.Name}
		if _, duplicate := s.helpers[key]; duplicate {
			s.helpers[key] = forwarding{}
			continue
		}
		params := map[*ast.Object]int{}
		i := 0
		for _, param := range fn.Type.Params.List {
			for _, id := range param.Names {
				if id.Obj != nil {
					params[id.Obj] = i
				}
				i++
			}
		}
		var result forwarding
		var count int
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.AssignStmt:
				for _, lhs := range x.Lhs {
					if id, ok := ast.Unparen(lhs).(*ast.Ident); ok {
						delete(params, id.Obj)
					}
				}
			case *ast.CallExpr:
				value, kind := s.codec(x)
				id, ok := ast.Unparen(value).(*ast.Ident)
				if !ok {
					break
				}
				if idx, ok := params[id.Obj]; ok {
					count++
					result = forwarding{index: idx, kind: kind, location: s.location(x), strictAt: s.strict[x].setting}
					if kind == "JSON decode" {
						if req := s.decoderRequest(x); req != nil {
							if pos, ok := params[req]; ok {
								result.requestParam = pos + 1
							}
						}
					}
				}
			}
			return true
		})
		if count != 1 {
			result = forwarding{}
		}
		s.helpers[key] = result
	}
}

func (s *source) forwardedCall(call *ast.CallExpr) {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || (id.Obj != nil && id.Obj.Kind != ast.Fun) {
		return
	}
	f := s.helpers[function{s.pkg, id.Name}]
	if f.kind == "" || len(call.Args) <= f.index {
		return
	}
	m := s.codecTarget(call.Args[f.index], f.kind)
	for _, field := range s.targets[m] {
		u := s.use(call, f.kind)
		u.Helper, u.StrictAt = f.location, f.strictAt
		s.record(field, u)
	}
}
