package openapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"gopkg.in/yaml.v3"
)

// Overlap identifies a divergent edit by JSON Pointer. A nil value means
// that side omitted the key. An explicit null is a non-nil YAML fragment.
type Overlap struct {
	Path     string  `json:"path"`
	Base     *string `json:"base"`
	Active   *string `json:"active"`
	Proposed *string `json:"proposed"`
}

type documentMerge struct {
	choices   map[string]string
	conflicts []Overlap
	err       error
}

func (m *documentMerge) fragment(n *yaml.Node) *string {
	if n == nil || m.err != nil {
		return nil
	}
	data, err := yaml.Marshal(n)
	if err != nil {
		m.err = err
		return nil
	}
	value := strings.TrimSuffix(string(data), "\n")
	if value == "" && n.ShortTag() == "!!null" {
		value = "null"
	}
	return &value
}

// MergeDocuments applies edits from a proposal to a newer document. It is a
// structural three-way merge, not a compatibility verdict. Always check its
// result against the active contract before opening a replacement review.
// Arrays are atomic, as positional edits can silently change their meaning.
func MergeDocuments(base, active, proposed string, choices map[string]string) (string, []Overlap, error) {
	documents := make([]*yaml.Node, 3)
	asJSON := true
	for i, src := range []string{base, active, proposed} {
		var doc yaml.Node
		if err := UnmarshalDocument(src, &doc); err != nil {
			return "", nil, err
		}
		if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
			return "", nil, fmt.Errorf("expected a mapping")
		}
		if err := prepareMerge(&doc, 0); err != nil {
			return "", nil, err
		}
		documents[i] = doc.Content[0]
		asJSON = asJSON && json.Valid([]byte(src))
	}
	m := documentMerge{choices: maps.Clone(choices)}
	merged := m.mergeValue(documents[0], documents[1], documents[2], "")
	if m.err != nil {
		return "", nil, m.err
	}
	if len(m.choices) > 0 {
		return "", nil, fmt.Errorf("choose active or proposed only for an overlapping path")
	}
	if len(m.conflicts) > 0 {
		return "", m.conflicts, nil
	}
	if sameMergeValue(merged, documents[1]) {
		return active, nil, nil
	}
	if sameMergeValue(merged, documents[2]) {
		return proposed, nil, nil
	}
	var data []byte
	var err error
	if asJSON {
		data, err = json.MarshalIndent(mergeJSON(merged), "", "  ")
	} else {
		data, err = yaml.Marshal(merged)
	}
	if err != nil {
		return "", nil, err
	}
	// Refuse a lossy encoder round trip (including a scalar changing type).
	var check yaml.Node
	if err := UnmarshalDocument(string(data), &check); err != nil {
		return "", nil, err
	}
	if len(check.Content) != 1 || !sameMergeValue(merged, check.Content[0]) {
		return "", nil, fmt.Errorf("could not preserve all merged values")
	}
	return string(data), nil, nil
}

// Ignore location and presentation when comparing values. Alias expansion,
// merge keys and non-scalar keys require a human choice. In particular, never
// collapse a numeric HTTP status and a quoted key with the same spelling.
func prepareMerge(n *yaml.Node, depth int) error {
	if depth > 128 {
		return fmt.Errorf("document is too deeply nested for automatic merging")
	}
	if n.Kind == yaml.AliasNode || n.Anchor != "" || n.ShortTag() == "!!merge" || n.Style&yaml.TaggedStyle != 0 {
		return fmt.Errorf("merge YAML anchors, aliases or explicit tags manually at line %d", n.Line)
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || (k.ShortTag() != "!!str" && k.ShortTag() != "!!int") || seen[k.Value] {
				return fmt.Errorf("ambiguous mapping key on line %d", k.Line)
			}
			seen[k.Value] = true
		}
	}
	for _, c := range n.Content {
		if err := prepareMerge(c, depth+1); err != nil {
			return err
		}
	}
	n.Line, n.Column = 0, 0
	return nil
}

func mergeEntries(n *yaml.Node) map[string]*yaml.Node {
	m := make(map[string]*yaml.Node, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		m[n.Content[i].Value] = n.Content[i+1]
	}
	return m
}

func sameMergeValue(a, b *yaml.Node) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Kind != b.Kind || a.ShortTag() != b.ShortTag() || a.Value != b.Value || len(a.Content) != len(b.Content) {
		return false
	}
	if a.Kind == yaml.MappingNode {
		byName := mergeEntries(b)
		for i := 0; i < len(a.Content); i += 2 {
			if !sameMergeValue(a.Content[i+1], byName[a.Content[i].Value]) {
				return false
			}
		}
	} else {
		for i := range a.Content {
			if !sameMergeValue(a.Content[i], b.Content[i]) {
				return false
			}
		}
	}
	return true
}

func (m *documentMerge) mergeValue(base, active, proposed *yaml.Node, path string) *yaml.Node {
	// Descend only through objects present in all three versions. Two different
	// creations at the same key, or a deletion racing an edit, are conflicts.
	if base == nil || active == nil || proposed == nil || base.Kind != yaml.MappingNode || active.Kind != yaml.MappingNode || proposed.Kind != yaml.MappingNode {
		switch {
		case sameMergeValue(base, proposed), sameMergeValue(active, proposed):
			return active
		case sameMergeValue(base, active):
			return proposed
		default:
			switch m.choices[path] {
			case "active":
				delete(m.choices, path)
				return active
			case "proposed":
				delete(m.choices, path)
				return proposed
			}
			if len(m.conflicts) >= 256 {
				m.err = fmt.Errorf("more than 256 overlapping edits need manual review")
				return nil
			}
			m.conflicts = append(m.conflicts, Overlap{Path: path, Base: m.fragment(base), Active: m.fragment(active), Proposed: m.fragment(proposed)})
			return nil
		}
	}
	original, left, right := mergeEntries(base), mergeEntries(active), mergeEntries(proposed)
	result := *active
	result.Content = nil
	// Retain published key order and append new draft keys in source order.
	for _, src := range []*yaml.Node{active, proposed} {
		for i := 0; i < len(src.Content); i += 2 {
			key := src.Content[i]
			k := key.Value
			if src == proposed && left[k] != nil {
				continue
			}
			pointer := strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
			v := m.mergeValue(original[k], left[k], right[k], path+"/"+pointer)
			if v != nil {
				result.Content = append(result.Content, key, v)
			}
		}
	}
	return &result
}

// All three inputs must be JSON before using this encoder. Keep number
// lexemes intact, including integers beyond float64 precision.
func mergeJSON(n *yaml.Node) any {
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			m[n.Content[i].Value] = mergeJSON(n.Content[i+1])
		}
		return m
	case yaml.SequenceNode:
		list := make([]any, len(n.Content))
		for i, c := range n.Content {
			list[i] = mergeJSON(c)
		}
		return list
	default:
		if n.Style&yaml.DoubleQuotedStyle != 0 {
			return n.Value
		}
		return json.RawMessage(n.Value)
	}
}
