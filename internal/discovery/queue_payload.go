package discovery

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"strings"
)

// QueuePayload is evidence of a value assigned to a message. The queue
// registration does not prove delivery, decoding, or schema compatibility.
type QueuePayload struct {
	Codec     string       `json:"codec"`
	Message   string       `json:"message"`
	Parameter string       `json:"parameter"`
	Encode    string       `json:"encode"`
	Value     string       `json:"value"`
	Schema    *QueueSchema `json:"possible_schema,omitempty"`
	goPackage string
}

type QueueSchema struct {
	csharp, java string
	repeated     map[string]bool
	Name         string       `json:"name"`
	File         string       `json:"file"`
	Start        int          `json:"start"`
	End          int          `json:"end"`
	Fields       []QueueField `json:"-"`
}

type QueueField struct {
	Name   string `json:"name"`
	Number int    `json:"number"`
	Line   int    `json:"line"`
}

// Use physical positions and the identity of the local objects. Finding
// Marshal anywhere in a publisher file is insufficient: a record can carry
// different encodings for Key and Value.
func goQueueEncodings(set *token.FileSet, file *ast.File, filename string) map[token.Pos]*QueuePayload {
	imports := queueImports{}
	for _, spec := range file.Imports {
		pkg := goLiteral(spec.Path)
		name := path.Base(pkg)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name == "_" {
			continue
		}
		if name == "." || imports[name] != "" {
			return nil
		}
		imports[name] = pkg
	}
	loc := func(n ast.Node) string {
		return fmt.Sprintf("%s:%d", filename, set.PositionFor(n.Pos(), false).Line)
	}
	out := map[token.Pos]*QueuePayload{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		params := map[*ast.Object]*ast.Field{}
		for _, f := range fn.Type.Params.List {
			for _, id := range f.Names {
				if id.Obj != nil {
					params[id.Obj] = f
				}
			}
		}
		// Require exactly the declaration and the use in the record. A
		// write, an escaped alias, or another use invalidates the lead.
		uses := map[*ast.Object]int{}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Obj != nil {
				uses[id.Obj]++
			}
			return true
		})
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			record, ok := n.(*ast.CompositeLit)
			if !ok || record.Type == nil {
				return true
			}
			id, ok := imports.value(record).(*ast.Ident)
			if !ok || id.Obj == nil || uses[id.Obj] != 2 {
				return true
			}
			assign, ok := id.Obj.Decl.(*ast.AssignStmt)
			if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 || assign.End() > record.Pos() {
				return true
			}
			first, ok := assign.Lhs[0].(*ast.Ident)
			if !ok || first.Obj != id.Obj {
				return true
			}
			call, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			pkg, method := imports.selector(call.Fun)
			if method != "Marshal" || (pkg != "google.golang.org/protobuf/proto" && pkg != "github.com/golang/protobuf/proto") {
				return true
			}
			input, ok := ast.Unparen(call.Args[0]).(*ast.Ident)
			if !ok || params[input.Obj] == nil {
				return true
			}
			param := params[input.Obj]
			ptr, ok := ast.Unparen(param.Type).(*ast.StarExpr)
			if !ok {
				return true
			}
			typ, msg := imports.selector(ptr.X)
			if typ == "" || !queueIdentifier.MatchString(msg) || !ast.IsExported(msg) {
				return true
			}
			out[record.Pos()] = &QueuePayload{Codec: "protobuf", Message: msg, Parameter: loc(param), Encode: loc(call), Value: loc(goStructFieldExpr(record, "Value")), goPackage: typ}
			return true
		})
	}
	return out
}

func (p *QueuePayload) acceptsPackage(pkg string) bool {
	return p.goPackage == pkg || strings.HasSuffix(p.goPackage, "/"+pkg)
}

func (res *AutoDetectResult) QueuePayload(service, operation string) *QueuePayload {
	return res.queuePayloads[service][operation]
}

type queueImports map[string]string

func (imports queueImports) selector(x ast.Expr) (string, string) {
	sel, ok := ast.Unparen(x).(*ast.SelectorExpr)
	if !ok {
		return "", ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Obj != nil {
		return "", ""
	}
	return imports[pkg.Name], sel.Sel.Name
}

func (imports queueImports) value(record *ast.CompositeLit) ast.Expr {
	broker, name := imports.selector(record.Type)
	value := goStructFieldExpr(record, "Value")
	if value == nil {
		return nil
	}
	body := ast.Unparen(value)
	switch broker {
	case "github.com/IBM/sarama", "github.com/Shopify/sarama":
		encoder, ok := body.(*ast.CallExpr)
		if name != "ProducerMessage" || !ok || len(encoder.Args) != 1 {
			return nil
		}
		if pkg, method := imports.selector(encoder.Fun); pkg != broker || method != "ByteEncoder" {
			return nil
		}
		body = ast.Unparen(encoder.Args[0])
	case "github.com/twmb/franz-go/pkg/kgo":
		if name != "Record" {
			return nil
		}
	case "github.com/segmentio/kafka-go":
		if name != "Message" {
			return nil
		}
	default:
		return nil
	}

	return body
}
