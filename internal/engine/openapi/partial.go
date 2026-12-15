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
	return comparePartialPaths(before, after, "")
}

// When a schema is missing, exclude paths using the pointer in either
// document. Its use may have moved between versions. In that mode
// reject duplicates and aliases even inside the paths being excluded.
func comparePartialPaths(before, after, ref string) (changes []domain.DiffChange, omitted int) {
	var docs [2]yaml.Node
	var paths [2]*yaml.Node
	duplicates := ref == ""
	exclude := map[string]bool{}
	for i, raw := range []string{before, after} {
		if len(raw) > partialDocumentLimit || UnmarshalDocument(raw, &docs[i]) != nil || len(docs[i].Content) != 1 {
			return nil, 0
		}
		if !duplicates {
			comparisons := int64(16 << 20)
			if prepareMerge(&docs[i], 0) != nil || !independentPaths(&docs[i], &comparisons) {
				return nil, 0
			}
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
			if !partialPathItem(body) {
				return nil, 0
			}
			if !duplicates {
				var sites []int
				if !referenceLines(body, ref, "", 0, &sites) {
					return nil, 0
				}
				if len(sites) > 0 {
					exclude[key.Value] = true
				}
			} else if seen[key.Value] {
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
				if !duplicates {
					continue
				}
				// Give each excluded copy its own validation slot. No copy
				// can mask a second parse error or enter the actual diff.
				slot := *key
				slot.Value = "/" + strconv.Itoa(len(removed))
				removed = append(removed, &slot, body)
			} else {
				keep = append(keep, key, body)
			}
		}
		if duplicates && len(removed) > 0 {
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

// The ordinary parser skips unrecognized methods and some malformed
// response containers. In an already rejected document those omissions
// would produce spurious endpoint, status, media or schema removals.
func partialPathItem(body *yaml.Node) bool {
	for method, op := range literalEntries(body) {
		switch method.Value {
		case "$ref", "summary", "description", "parameters", "servers":
			continue
		}
		if strings.HasPrefix(method.Value, "x-") {
			continue
		}
		if !slices.Contains(httpMethods, method.Value) || op.Kind != yaml.MappingNode {
			return false
		}
		for key, value := range literalEntries(op) {
			if key.ShortTag() != "!!str" || key.Value == "$ref" || key.Value == "responses" && !partialResponses(value) {
				return false
			}
		}
	}
	return true
}

func partialResponses(responses *yaml.Node) bool {
	if responses.Kind != yaml.MappingNode {
		return false
	}
	for code, response := range literalEntries(responses) {
		if strings.HasPrefix(code.Value, "x-") {
			continue
		}
		if !literalStatus.MatchString(code.Value) || response.Kind != yaml.MappingNode {
			return false
		}
		for key, value := range literalEntries(response) {
			if key.ShortTag() != "!!str" {
				return false
			}
			if key.Value != "content" {
				continue
			}
			if value.Kind != yaml.MappingNode {
				return false
			}
			for name, media := range literalEntries(value) {
				if strings.HasPrefix(name.Value, "x-") && !strings.Contains(name.Value, "/") {
					continue
				}
				if name.ShortTag() != "!!str" || media.Kind != yaml.MappingNode {
					return false
				}
			}
		}
	}
	return true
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
