package openapi

import (
	"iter"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// OperationSite records literal evidence, never a validated contract. A repeated
// path can hide a method entirely, so retain each path even when that copy
// omits the method (MethodLine == 0). Lines are one-based and inclusive.
type OperationSite struct {
	PathLine   int      `json:"path_line"`
	MethodLine int      `json:"method_line,omitempty"`
	LastLine   int      `json:"-"`
	Responses  []string `json:"responses,omitempty"`
}

var literalStatus = regexp.MustCompile(`^([1-5]([0-9]{2}|XX)|default)$`)

// OperationSites keeps duplicate keys visible even when Parse rejects a
// document. Do not follow aliases or references into unrelated source ranges.
func OperationSites(raw string) map[string][]OperationSite {
	return operationSites(nil, "", raw)
}

// AddDocument builds the reverse component index from the same syntax tree.
// Context lookups only need the operation sites.
func (b *ComponentBuilder) AddDocument(file, raw string) map[string][]OperationSite {
	return operationSites(b, file, raw)
}

func operationSites(b *ComponentBuilder, file, raw string) map[string][]OperationSite {
	var doc yaml.Node
	if UnmarshalDocument(raw, &doc) != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil
	}
	type item struct {
		line    int
		methods map[string][]OperationSite
	}
	methods := httpMethods
	for key, v := range literalEntries(doc.Content[0]) {
		if key.Value == "openapi" && strings.HasPrefix(v.Value, "3.2.") {
			methods = methods32
		}
	}
	refs := b != nil && len(raw) <= partialDocumentLimit && strings.Contains(raw, "components") && b.addDefinitions(file, doc.Content[0])
	paths := map[string][]item{}
	for path, body := range literalPaths(doc.Content[0]) {
		p := item{path.Line, map[string][]OperationSite{}}
		for method, op := range literalEntries(body) {
			if !slices.Contains(methods, method.Value) {
				continue
			}
			if refs && len(path.Value) <= 256 {
				b.walk(op, "operation", componentEdge{file: file, operation: strings.ToUpper(method.Value) + " " + path.Value}, 0)
			}
			site := OperationSite{PathLine: path.Line, MethodLine: method.Line, LastLine: lastSourceLine(op)}
			for k, v := range literalEntries(op) {
				if k.Value != "responses" {
					continue
				}
				for code := range literalEntries(v) {
					if literalStatus.MatchString(code.Value) {
						site.Responses = append(site.Responses, code.Value)
					}
				}
			}
			slices.Sort(site.Responses)
			site.Responses = slices.Compact(site.Responses)
			p.methods[method.Value] = append(p.methods[method.Value], site)
		}
		paths[path.Value] = append(paths[path.Value], p)
	}
	out := map[string][]OperationSite{}
	for path, items := range paths {
		for _, method := range methods {
			if !slices.ContainsFunc(items, func(p item) bool { return len(p.methods[method]) > 0 }) {
				continue
			}
			key := strings.ToUpper(method) + " " + path
			for _, p := range items {
				sites := p.methods[method]
				if len(sites) == 0 {
					sites = []OperationSite{{PathLine: p.line}}
				}
				out[key] = append(out[key], sites...)
			}
		}
	}
	return out
}

func lastSourceLine(n *yaml.Node) int {
	for len(n.Content) > 0 {
		n = n.Content[len(n.Content)-1]
	}
	return n.Line
}

// Decoding into a struct would reject repeated top-level paths keys before
// we could show the competing declarations. Visit each literal map in order.
func literalPaths(root *yaml.Node) iter.Seq2[*yaml.Node, *yaml.Node] {
	return func(yield func(*yaml.Node, *yaml.Node) bool) {
		for key, section := range literalEntries(root) {
			if key.Value != "paths" {
				continue
			}
			for path, body := range literalEntries(section) {
				if strings.HasPrefix(path.Value, "/") && !yield(path, body) {
					return
				}
			}
		}
	}
}

func literalEntries(n *yaml.Node) iter.Seq2[*yaml.Node, *yaml.Node] {
	return func(yield func(*yaml.Node, *yaml.Node) bool) {
		if n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Kind == yaml.ScalarNode && !yield(n.Content[i], n.Content[i+1]) {
				return
			}
		}
	}
}
