package wireuse

import (
	"go/ast"
	"go/token"
	"path"
)

// HandlerDecode describes a syntactic path into a package-local Go value.
// A wrapper can return data from another source. Even a direct Body read
// cannot show which keys a particular caller actually sends.
type HandlerDecode struct {
	Type     string `json:"type"`
	Input    string `json:"input"`
	Location string `json:"location"`
	Call     string `json:"call,omitempty"`
	BodyRead string `json:"body_read,omitempty"`
	StrictAt string `json:"strict_at,omitempty"`
	Package  string `json:"-"`
	Line     int    `json:"-"`
}

// HandlerDecodes uses the parser's declaration identities. The caller must
// still verify the surrounding handler and a unique top-level declaration.
func HandlerDecodes(set *token.FileSet, file *ast.File) []HandlerDecode {
	name := set.PositionFor(file.Pos(), false).Filename
	s := source{
		lookup: &lookup{},
		fs:     set, path: name, scope: file.Scope, local: true,
	}
	s.readImports(file)
	if s.httpAlias == "" || s.jsonAlias == "" {
		return nil
	}
	s.strict = s.strictDecodes(file)
	var refs map[*ast.Object]int
	if s.bytesAlias != "" && s.ioAlias != "" {
		refs = map[*ast.Object]int{}
		for node := range ast.Preorder(file) {
			if id, ok := node.(*ast.Ident); ok && id.Obj != nil {
				refs[id.Obj]++
			}
		}
	}
	var hits []HandlerDecode
	for n := range ast.Preorder(file) {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			continue
		}
		reader := s.decoderInput(call)
		if reader == nil {
			continue
		}
		input := s.requestInput(reader)
		var readAt string
		if input == "" && refs != nil {
			if read := s.bufferedBody(reader, refs); read != nil {
				input, readAt = "buffered_body", s.location(read)
			}
		}
		if input == "" {
			continue
		}
		m := s.codecTarget(call.Args[0], "JSON decode")
		if m.dir != path.Dir(name) || m.name == "" {
			continue
		}
		hits = append(hits, HandlerDecode{
			Type: m.name, Package: file.Name.Name, Line: set.PositionFor(call.Pos(), false).Line,
			Location: s.location(call), StrictAt: s.strict[call].setting, Input: input, BodyRead: readAt,
		})
	}
	return hits
}

func (s *source) decoderInput(call *ast.CallExpr) ast.Expr {
	if reader := s.strict[call].reader; reader != nil {
		return reader
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Decode" {
		return nil
	}
	ctor, ok := ast.Unparen(sel.X).(*ast.CallExpr)
	if !ok || len(ctor.Args) != 1 || packageMember(ctor.Fun, s.jsonAlias) != "NewDecoder" {
		return nil
	}
	return ctor.Args[0]
}

// Require an explicit *http.Request parameter.
func (s *source) isRequest(x ast.Expr) bool {
	id, ok := ast.Unparen(x).(*ast.Ident)
	if !ok || id.Obj == nil || id.Obj.Kind != ast.Var {
		return false
	}
	field, ok := id.Obj.Decl.(*ast.Field)
	if !ok {
		return false
	}
	ptr, ok := ast.Unparen(field.Type).(*ast.StarExpr)
	return ok && packageMember(ast.Unparen(ptr.X), s.httpAlias) == "Request"
}

func (s *source) requestInput(expr ast.Expr) string {
	body := func(x ast.Expr) bool {
		sel, ok := ast.Unparen(x).(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "Body" && s.isRequest(sel.X)
	}
	if body(expr) {
		return "body"
	}
	if call, ok := ast.Unparen(expr).(*ast.CallExpr); ok {
		for _, a := range call.Args {
			if body(a) || s.isRequest(a) {
				return "wrapper"
			}
		}
	}
	return ""
}

// Follow a single-use buffer from ReadAll into bytes.NewReader. Any other
// reference to the slice could allow an intervening write.
func (s *source) bufferedBody(reader ast.Expr, refs map[*ast.Object]int) *ast.CallExpr {
	ctor, ok := ast.Unparen(reader).(*ast.CallExpr)
	if !ok || len(ctor.Args) != 1 || packageMember(ctor.Fun, s.bytesAlias) != "NewReader" {
		return nil
	}
	id, ok := ast.Unparen(ctor.Args[0]).(*ast.Ident)
	if !ok || id.Obj == nil || refs[id.Obj] != 2 {
		return nil
	}
	read := twoResultCall(id, token.NoPos)
	if read == nil || len(read.Args) != 1 || packageMember(read.Fun, s.ioAlias) != "ReadAll" {
		return nil
	}
	src := read.Args[0]
	if bounded, ok := ast.Unparen(src).(*ast.CallExpr); ok {
		switch {
		case packageMember(bounded.Fun, s.httpAlias) == "MaxBytesReader" && len(bounded.Args) == 3:
			src = bounded.Args[1]
		case packageMember(bounded.Fun, s.ioAlias) == "LimitReader" && len(bounded.Args) == 2:
			src = bounded.Args[0]
		default:
			return nil
		}
	}
	if s.requestInput(src) != "body" {
		return nil
	}
	return read
}
