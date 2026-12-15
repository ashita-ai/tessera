package openapi

import (
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
)

const partialDocumentLimit = 8 << 20

// CompareUnambiguousPaths supplies diagnostic evidence after a failed strict
// comparison. It never chooses a duplicate or establishes compatibility.
// An omitted count of zero means no partial comparison was available.
func CompareUnambiguousPaths(before, after string) (changes []domain.DiffChange, omitted int) {
	var docs [2]yaml.Node
	var paths [2]*yaml.Node
	exclude := map[string]bool{}
	for i, raw := range []string{before, after} {
		if len(raw) > partialDocumentLimit || UnmarshalDocument(raw, &docs[i]) != nil || len(docs[i].Content) != 1 {
			return nil, 0
		}
		for key, section := range literalEntries(docs[i].Content[0]) {
			if key.Value == "paths" {
				if paths[i] != nil || section.Kind != yaml.MappingNode {
					return nil, 0
				}
				paths[i] = section
			}
		}
		if paths[i] == nil {
			return nil, 0
		}
		seen := map[string]bool{}
		for j := 0; j < len(paths[i].Content); j += 2 {
			key, body := paths[i].Content[j], paths[i].Content[j+1]
			if key.Kind != yaml.ScalarNode || !strings.HasPrefix(key.Value, "/") ||
				strings.ContainsAny(key.Value, "?#\r\n\t ") || body.Kind != yaml.MappingNode {
				return nil, 0
			}
			// A malformed method must not look like an endpoint removal.
			for method, op := range literalEntries(body) {
				if slices.Contains(httpMethods, method.Value) && op.Kind != yaml.MappingNode {
					return nil, 0
				}
			}
			if seen[key.Value] {
				exclude[key.Value] = true
			}
			seen[key.Value] = true
		}
	}
	if len(exclude) == 0 {
		return nil, 0
	}

	var narrowed [2]string
	for i, section := range paths {
		var keep, removed []*yaml.Node
		for key, body := range literalEntries(section) {
			if exclude[key.Value] {
				// Give each excluded copy its own validation slot. No copy
				// can mask a second parse error or enter the actual diff.
				slot := *key
				slot.Value = "/" + strconv.Itoa(len(removed))
				removed = append(removed, &slot, body)
			} else {
				keep = append(keep, key, body)
			}
		}
		if len(removed) > 0 {
			section.Content = removed
			if _, err := parseOpenAPI(partialDocument(&docs[i])); err != nil {
				return nil, 0
			}
		}
		section.Content = keep
		narrowed[i] = partialDocument(&docs[i])
	}
	diff, err := New().Diff(narrowed[0], narrowed[1], domain.CompatBackward)
	if err != nil {
		return nil, 0
	}
	for _, ch := range diff.Changes {
		if ch.Severity == domain.SeverityBreaking && ch.Operation != "" {
			changes = append(changes, ch)
		}
	}
	return changes, len(exclude)
}

// Reuse the merge safeguards against anchors, ambiguous keys, deep nesting
// and lossy YAML round trips. An empty result cannot pass strict parsing.
func partialDocument(doc *yaml.Node) string {
	// yaml.v3 compares every pair of keys when decoding into Go maps.
	// Bound the extra strict parses even for many wide, shallow maps.
	comparisons := int64(16 << 20)
	if prepareMerge(doc, 0) != nil || !independentPaths(doc, &comparisons) {
		return ""
	}
	raw, err := yaml.Marshal(doc)
	if err != nil || len(raw) > partialDocumentLimit {
		return ""
	}
	var check yaml.Node
	if UnmarshalDocument(string(raw), &check) != nil || !sameMergeValue(doc, &check) {
		return ""
	}
	return string(raw)
}

func independentPaths(n *yaml.Node, comparisons *int64) bool {
	if n.Kind == yaml.MappingNode {
		keys := int64(len(n.Content) / 2)
		*comparisons -= keys * (keys - 1) / 2
		if *comparisons < 0 {
			return false
		}
	}
	for key, v := range literalEntries(n) {
		switch key.Value {
		case "$ref", "$dynamicRef", "$recursiveRef", "operationRef":
			if v.Kind != yaml.ScalarNode || !strings.HasPrefix(v.Value, "#/") ||
				strings.HasPrefix(v.Value, "#/paths") || strings.Contains(v.Value, "%") {
				return false
			}
		}
	}
	for _, child := range n.Content {
		if !independentPaths(child, comparisons) {
			return false
		}
	}
	return true
}
