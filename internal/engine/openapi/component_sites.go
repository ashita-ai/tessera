package openapi

import (
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// ComponentBuilder joins only source documents supplied by discovery.
// Neither queries nor references cause a file read. Index discards pointer
// strings and retains source coordinates and operation IDs.
type ComponentBuilder struct {
	defs  map[string]map[string]*componentSite
	sites []*componentSite
}

type ComponentIndex map[string][]*componentSite

type componentSite struct {
	file       string
	start, end int
	incoming   []componentEdge
}

type componentEdge struct {
	file      string
	owner     *componentSite
	operation string
	line      int
}

type ComponentUse struct {
	Start, End          int
	Lines, SiblingLines []int
}

func (b *ComponentBuilder) site(file, ref string) *componentSite {
	if b.defs == nil {
		b.defs = map[string]map[string]*componentSite{}
	}
	if b.defs[file] == nil {
		b.defs[file] = map[string]*componentSite{}
	}
	if b.defs[file][ref] == nil {
		b.defs[file][ref] = &componentSite{file: file}
		b.sites = append(b.sites, b.defs[file][ref])
	}
	return b.defs[file][ref]
}

func (b *ComponentBuilder) Index() ComponentIndex {
	index := ComponentIndex{}
	for _, site := range b.sites {
		if len(site.incoming) > 0 {
			index[site.file] = append(index[site.file], site)
		}
	}
	return index
}

// Uses returns one short reference chain per operation, walking backwards
// from the requested line. Cross at most one file boundary. For file-only
// queries show external references even if the target is absent.
func (idx ComponentIndex) Uses(file string, line int) map[string]map[string]ComponentUse {
	type step struct {
		site *componentSite
		use  ComponentUse
	}
	var queue []step
	seen := map[*componentSite]bool{}
	for _, site := range idx[file] {
		if line == 0 || site.start > 0 && site.start <= line && line <= site.end {
			queue = append(queue, step{site, ComponentUse{Start: site.start, End: site.end}})
			seen[site] = true
		}
	}
	if len(queue) == 0 {
		return nil
	}
	out := map[string]map[string]ComponentUse{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if len(cur.use.Lines)+len(cur.use.SiblingLines) >= 16 {
			continue
		}
		for _, edge := range cur.site.incoming {
			if cur.site.file != edge.file && cur.site.file != file || line == 0 && edge.file == file {
				continue
			}
			if edge.owner != nil && (seen[edge.owner] || edge.owner.start <= 0) {
				continue
			}
			use := cur.use
			if cur.site.file != edge.file {
				use.SiblingLines, use.Lines = use.Lines, nil
			}
			use.Lines = append([]int{edge.line}, use.Lines...)
			if edge.owner != nil {
				seen[edge.owner] = true
				queue = append(queue, step{edge.owner, use})
			} else if _, ok := out[edge.file][edge.operation]; !ok {
				if out[edge.file] == nil {
					out[edge.file] = map[string]ComponentUse{}
				}
				out[edge.file][edge.operation] = use
			}
		}
	}
	return out
}

var componentKey = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
var componentPointer = regexp.MustCompile(`^#/components/(schemas|responses|parameters|headers|requestBodies|mediaTypes)/[a-zA-Z0-9_.-]{1,128}$`)

// AddFragment accepts standalone components maps with no operation surface.
func (b *ComponentBuilder) AddFragment(file, raw string) {
	if root := fragmentRoot(raw); root != nil {
		b.addDefinitions(file, root)
	}
}

func fragmentRoot(raw string) *yaml.Node {
	var doc yaml.Node
	if len(raw) > partialDocumentLimit || UnmarshalDocument(raw, &doc) != nil || len(doc.Content) != 1 {
		return nil
	}
	root := doc.Content[0]
	// Fragments can also carry a top-level security requirement. Do not
	// interpret paths or arbitrary application configuration as a fragment.
	found := false
	for k, v := range literalEntries(root) {
		switch k.Value {
		case "security":
			if v.Kind != yaml.SequenceNode {
				return nil
			}
		case "components":
			if found || v.Kind != yaml.MappingNode {
				return nil
			}
			for kind, entries := range literalEntries(v) {
				if entries.Kind == yaml.MappingNode && componentGroup(kind.Value) {
					found = true
					break
				}
			}
		default:
			return nil
		}
	}
	if found {
		return root
	}
	return nil
}

// IsComponentFragment excludes configuration files with unrelated keys.
func IsComponentFragment(raw string) bool { return fragmentRoot(raw) != nil }

func componentGroup(kind string) bool {
	switch kind {
	case "schemas", "responses", "parameters", "headers", "requestBodies", "mediaTypes":
		return true
	}
	return false
}

func (b *ComponentBuilder) addDefinitions(file string, root *yaml.Node) bool {
	for key := range literalEntries(root) {
		if key.Value == "$self" {
			return false
		}
	}
	for key, section := range literalEntries(root) {
		if key.Value != "components" {
			continue
		}
		for kind, group := range literalEntries(section) {
			if !componentGroup(kind.Value) {
				continue
			}
			for name, body := range literalEntries(group) {
				if !componentKey.MatchString(name.Value) {
					continue
				}
				site := b.site(file, "#/components/"+kind.Value+"/"+name.Value)
				if site.start != 0 {
					site.start = -1 // Conflicting declarations cannot identify a unique definition.
					continue
				}
				site.start, site.end = name.Line, lastSourceLine(body)
				b.walk(body, kind.Value, componentEdge{file: file, owner: site}, 0)
			}
		}
	}
	return true
}

func (b *ComponentBuilder) target(file, ref string) *componentSite {
	if componentPointer.MatchString(ref) {
		return b.site(file, ref)
	}
	if parts := siblingComponent.FindStringSubmatch(ref); parts != nil {
		return b.site(path.Join(path.Dir(file), parts[1]), ref[strings.IndexByte(ref, '#'):])
	}
	return nil
}

// Walk known object positions only. Examples, extensions and arbitrary
// instance data can contain identical $ref strings.
func (b *ComponentBuilder) walk(n *yaml.Node, kind string, edge componentEdge, depth int) {
	if depth > 96 || n.Kind != yaml.MappingNode {
		return
	}
	if kind == "schemas" {
		for k := range literalEntries(n) {
			if k.Value == "$id" {
				return
			}
		}
	}
	for k, v := range literalEntries(n) {
		if k.Value == "$ref" && kind != "operation" && v.Kind == yaml.ScalarNode && v.ShortTag() == "!!str" {
			target := b.target(edge.file, v.Value)
			if target != nil {
				edge.line = k.Line
				target.incoming = append(target.incoming, edge)
			}
			continue
		}
		var one, list, group string
		switch kind {
		case "operation":
			switch k.Value {
			case "requestBody":
				one = "requestBodies"
			case "responses":
				group = "responses"
			case "parameters":
				list = "parameters"
			}
		case "responses", "headers", "parameters", "requestBodies":
			switch k.Value {
			case "content":
				group = "mediaTypes"
			case "schema":
				if kind == "headers" || kind == "parameters" {
					one = "schemas"
				}
			case "headers":
				if kind == "responses" {
					group = "headers"
				}
			}
		case "mediaTypes":
			if k.Value == "schema" {
				one = "schemas"
			}
		case "schemas":
			switch k.Value {
			case "items", "additionalProperties", "not", "contains", "propertyNames", "if", "then", "else", "unevaluatedItems", "unevaluatedProperties":
				one = "schemas"
			case "anyOf", "oneOf", "allOf", "prefixItems":
				list = "schemas"
			case "properties", "patternProperties", "dependentSchemas":
				group = "schemas"
			}
		}
		switch {
		case one != "":
			b.walk(v, one, edge, depth+1)
		case list != "" && v.Kind == yaml.SequenceNode:
			for _, item := range v.Content {
				b.walk(item, list, edge, depth+1)
			}
		case group != "":
			for name, item := range literalEntries(v) {
				if group == "responses" && !literalStatus.MatchString(name.Value) || group == "mediaTypes" && strings.HasPrefix(name.Value, "x-") {
					continue
				}
				b.walk(item, group, edge, depth+1)
			}
		}
	}
}
