package discovery

import (
	"bytes"
	"io/fs"
	"regexp"
	"strings"

	"github.com/bufbuild/protocompile/ast"
	"github.com/bufbuild/protocompile/parser"
	"github.com/bufbuild/protocompile/reporter"
)

var queueIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,95}$`)

// Match original source coordinates, including message-only files that
// do not define any RPC. No import, option or generated path is opened.
func (res *AutoDetectResult) queueSchemas(tree fs.FS) {
	if len(res.queuePayloads) == 0 || len(res.protoPaths) > 256 {
		return
	}
	byName := map[string][]*QueuePayload{}
	for _, byOp := range res.queuePayloads {
		for _, p := range byOp {
			if p != nil {
				byName[p.Message] = append(byName[p.Message], p)
			}
		}
	}
	if len(byName) == 0 {
		return
	}
	remaining := 8 << 20
	budget := 8192
	// NodeInfo computes source columns from the beginning of the line.
	// Bound the total work on generated one-line schemas.
	columns := 16 << 20
	candidates := map[*QueuePayload]*QueueSchema{}
	for _, file := range res.protoPaths {
		src, ok := readCandidate(tree, file, int64(remaining))
		if !ok {
			return
		}
		remaining -= len(src)
		if !bytes.Contains(src, []byte("go_package")) {
			continue
		}
		node, err := parser.Parse(file, bytes.NewReader(src), reporter.NewHandler(nil))
		if err != nil {
			return
		}
		pkg, goPkg := queuePackage(node)
		if goPkg == "" {
			continue
		}
		for _, item := range node.Decls {
			msg, ok := item.(*ast.MessageNode)
			if !ok {
				continue
			}
			matches := byName[msg.Name.Val]
			budget -= len(matches)
			if budget < 0 {
				return
			}
			var schema *QueueSchema
			for _, p := range matches {
				if !p.acceptsPackage(goPkg) {
					continue
				}
				if _, dup := candidates[p]; dup {
					candidates[p] = nil
					continue
				}
				if schema == nil {
					info := node.NodeInfo(msg)
					start, end := info.Start(), info.End()
					columns -= start.Col + end.Col
					if columns < 0 {
						return
					}
					schema = &QueueSchema{Name: pkg + msg.Name.Val, File: file, Start: start.Line, End: end.Line}
					names := map[string]bool{}
					numbers := map[uint64]bool{}
					for _, decl := range msg.Decls {
						f, ok := decl.(*ast.FieldNode)
						if !ok {
							continue
						}
						if f.Tag == nil || f.Tag.Val == 0 || f.Tag.Val > 536870911 || !queueIdentifier.MatchString(f.Name.Val) || len(schema.Fields) >= 128 {
							return
						}
						at := node.NodeInfo(f).Start()
						columns -= at.Col
						if columns < 0 || names[f.Name.Val] || numbers[f.Tag.Val] {
							return
						}
						names[f.Name.Val] = true
						numbers[f.Tag.Val] = true
						schema.Fields = append(schema.Fields, QueueField{Name: f.Name.Val, Number: int(f.Tag.Val), Line: at.Line})
					}
				}
				candidates[p] = schema
			}
		}
	}
	for p, schema := range candidates {
		p.Schema = schema
	}
}

func queuePackage(file *ast.FileNode) (string, string) {
	var pkg, goPkg string
	for _, decl := range file.Decls {
		switch item := decl.(type) {
		case *ast.PackageNode:
			if pkg != "" {
				return "", ""
			}
			pkg = string(item.Name.AsIdentifier()) + "."
			if len(pkg) > 140 {
				return "", ""
			}
		case *ast.OptionNode:
			parts := item.Name.Parts
			if len(parts) != 1 || parts[0].Open != nil || parts[0].Name.AsIdentifier() != "go_package" {
				continue
			}
			s, ok := item.Val.(ast.StringValueNode)
			if !ok || goPkg != "" {
				return "", ""
			}
			goPkg, _, _ = strings.Cut(s.AsString(), ";")
			if !strings.Contains(goPkg, "/") || !fs.ValidPath(goPkg) || len(goPkg) > 512 {
				return "", ""
			}
		}
	}
	return pkg, goPkg
}
