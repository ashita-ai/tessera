package discovery

import (
	"bytes"
	"io/fs"
	"path"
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
		generated := QueueSchema{File: file}
		generated.generatedNames(node, pkg)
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
					schema.csharp, schema.java = generated.csharp, generated.java
					schema.repeated = map[string]bool{}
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
						schema.repeated[f.Name.Val] = f.Label.Repeated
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

// Use explicit generator options when present. Keep the decoder unresolved
// on option conflicts or a default Java outer class that clashes with a type.
func (s *QueueSchema) generatedNames(node *ast.FileNode, pkg string) {
	pkg = strings.TrimSuffix(pkg, ".")
	pieces := strings.Split(pkg, ".")
	for i, part := range pieces {
		pieces[i] = queueMemberName(part)
	}
	cs := strings.Join(pieces, ".")
	j := pkg
	outer := queueMemberName(strings.ReplaceAll(strings.TrimSuffix(path.Base(s.File), ".proto"), "-", "_"))
	multiple := false
	seen := map[string]bool{}
	for _, decl := range node.Decls {
		item, ok := decl.(*ast.OptionNode)
		if !ok || len(item.Name.Parts) != 1 || item.Name.Parts[0].Open != nil {
			continue
		}
		option := string(item.Name.Parts[0].Name.AsIdentifier())
		switch option {
		case "java_multiple_files":
			if seen[option] {
				return
			}
			seen[option] = true
			flag, ok := item.Val.(ast.IdentValueNode)
			if !ok {
				return
			}
			multiple = flag.AsIdentifier() == "true"
		case "java_package", "java_outer_classname", "csharp_namespace":
			if seen[option] {
				return
			}
			seen[option] = true
			value, ok := item.Val.(ast.StringValueNode)
			if !ok || len(value.AsString()) > 192 {
				return
			}
			switch option {
			case "java_package":
				j = value.AsString()
			case "java_outer_classname":
				outer = value.AsString()
			case "csharp_namespace":
				cs = value.AsString()
			}
		}
	}
	s.csharp = cs
	if !multiple {
		if !queueIdentifier.MatchString(outer) {
			return
		}
		for _, decl := range node.Decls {
			switch v := decl.(type) {
			case *ast.MessageNode:
				if v.Name.Val == outer {
					return
				}
			case *ast.EnumNode:
				if v.Name.Val == outer {
					return
				}
			case *ast.ServiceNode:
				if v.Name.Val == outer {
					return
				}
			}
		}
		j = strings.TrimPrefix(j+"."+outer, ".")
	}
	s.java = j
}
