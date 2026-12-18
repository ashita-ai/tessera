package wireuse

import (
	"go/ast"
	"go/token"
)

type strictRead struct {
	setting string
	reader  ast.Expr
}

// Require one decoder binding, an unconditional policy call and the first
// Decode in the same straight-line block. Never infer this from a method
// spelling elsewhere in a function, a branch or a rebound decoder.
func (s *source) strictDecodes(file *ast.File) map[*ast.CallExpr]strictRead {
	if s.jsonAlias == "" {
		return nil
	}
	var found map[*ast.CallExpr]strictRead
	for node := range ast.Preorder(file) {
		block, ok := node.(*ast.BlockStmt)
		if !ok {
			continue
		}
		for i, stmt := range block.List {
			def, ok := stmt.(*ast.AssignStmt)
			if !ok || def.Tok != token.DEFINE || len(def.Lhs) != 1 || len(def.Rhs) != 1 {
				continue
			}
			ctor, ok := ast.Unparen(def.Rhs[0]).(*ast.CallExpr)
			if !ok || len(ctor.Args) != 1 || packageMember(ctor.Fun, s.jsonAlias) != "NewDecoder" {
				continue
			}
			id, ok := def.Lhs[0].(*ast.Ident)
			if !ok || id.Obj == nil || id.Obj.Decl != def {
				continue
			}
			var setting string
			for _, step := range block.List[i+1 : min(i+7, len(block.List))] {
				// A plain local variable declaration often separates these calls.
				if bareVar(step) {
					continue
				}
				call := firstDecodeCall(step)
				if call == nil {
					break
				}
				method, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					break
				}
				recv, ok := ast.Unparen(method.X).(*ast.Ident)
				if !ok || recv.Obj != id.Obj {
					break
				}
				if _, direct := step.(*ast.ExprStmt); direct && method.Sel.Name == "DisallowUnknownFields" && len(call.Args) == 0 {
					setting = s.location(call)
					continue
				}
				if method.Sel.Name == "Decode" && len(call.Args) == 1 && setting != "" {
					if found == nil {
						found = map[*ast.CallExpr]strictRead{}
					}
					found[call] = strictRead{setting: setting, reader: ctor.Args[0]}
				}
				break
			}
		}
	}
	return found
}

func bareVar(stmt ast.Stmt) bool {
	d, ok := stmt.(*ast.DeclStmt)
	if !ok {
		return false
	}
	group, ok := d.Decl.(*ast.GenDecl)
	if !ok || group.Tok != token.VAR {
		return false
	}
	for _, s := range group.Specs {
		v, ok := s.(*ast.ValueSpec)
		if !ok || len(v.Values) != 0 {
			return false
		}
	}
	return true
}

// In conditions the left operand executes before any short-circuit exit.
// Do not attribute work in an if body or its right operand to every path.
func firstDecodeCall(step ast.Stmt) *ast.CallExpr {
	var expr ast.Expr
	switch n := step.(type) {
	case *ast.IfStmt:
		if n.Init != nil {
			return firstDecodeCall(n.Init)
		}
		expr = n.Cond
	case *ast.AssignStmt:
		if len(n.Rhs) == 1 && len(n.Lhs) == 1 {
			expr = n.Rhs[0]
		}
	case *ast.ReturnStmt:
		if len(n.Results) == 1 {
			expr = n.Results[0]
		}
	case *ast.ExprStmt:
		expr = n.X
	}
	for {
		switch n := ast.Unparen(expr).(type) {
		case *ast.CallExpr:
			return n
		case *ast.BinaryExpr:
			expr = n.X
		default:
			return nil
		}
	}
}
