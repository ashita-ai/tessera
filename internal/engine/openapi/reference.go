package openapi

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Only the resolver can identify an absent schema. Do not parse arbitrary
// reference text, path names or values out of a diagnostic string.
type missingReference struct {
	ref    string
	schema bool
}

func (e *missingReference) Error() string {
	return fmt.Sprintf("cannot resolve %q. Bundle references into a single OpenAPI document", e.ref)
}

var localSchema = regexp.MustCompile(`^#/components/schemas/[a-zA-Z0-9_.-]{1,128}$`)

var siblingComponent = regexp.MustCompile(`^(?:\./)?([a-zA-Z0-9_][a-zA-Z0-9_.-]{0,120}\.(?:yaml|yml|json))#/components/(?:parameters|responses|headers|schemas|requestBodies|securitySchemes)/[a-zA-Z0-9_.-]{1,128}$`)

// SiblingReferenceSites reports literal sites of the resolver's first
// unresolved sibling component. The basename is for in-memory grouping only.
// Never read a referenced file or copy a pointer into the agent report.
func SiblingReferenceSites(raw string, err error) (string, []int) {
	var missing *missingReference
	if !errors.As(err, &missing) || len(raw) > partialDocumentLimit {
		return "", nil
	}
	parts := siblingComponent.FindStringSubmatch(missing.ref)
	if parts == nil {
		return "", nil
	}
	var doc yaml.Node
	if UnmarshalDocument(raw, &doc) != nil || len(doc.Content) != 1 {
		return "", nil
	}
	var lines []int
	for k, v := range literalEntries(doc.Content[0]) {
		if k.Value != "paths" && k.Value != "components" {
			continue
		}
		if !referenceLines(v, missing.ref, k.Value, 0, &lines) {
			return "", nil
		}
	}
	if len(lines) == 0 {
		return "", nil
	}
	return parts[1], slices.Compact(lines)
}

// DiagnoseMissingSchema locates literal references to the same absent local
// schema in the failed document. Only a successful strict comparison of the
// remaining paths may produce provisional hints. Never resolve another file.
func DiagnoseMissingSchema(before, after string, err error, baseline bool) (lines []int, changes []domain.DiffChange, omitted int) {
	var missing *missingReference
	if !errors.As(err, &missing) || !missing.schema || !localSchema.MatchString(missing.ref) {
		return nil, nil, 0
	}
	failed := after
	if baseline {
		failed = before
	}
	var doc yaml.Node
	if len(failed) > partialDocumentLimit || UnmarshalDocument(failed, &doc) != nil || len(doc.Content) != 1 {
		return nil, nil, 0
	}
	for _, item := range literalPaths(doc.Content[0]) {
		if !referenceLines(item, missing.ref, "", 0, &lines) {
			return nil, nil, 0
		}
	}
	if len(lines) == 0 {
		return nil, nil, 0
	}
	lines = slices.Compact(lines)
	if before == "" || after == "" {
		return lines, nil, 0
	}
	changes, omitted = comparePartialPaths(before, after, missing.ref)
	return lines, changes, omitted
}

// Walk literal syntax only, never alias targets. Ignore examples and
// extensions which can contain a literal copy of an otherwise valid $ref.
func referenceLines(n *yaml.Node, ref, parent string, depth int, lines *[]int) bool {
	if depth > 128 || n.Kind == yaml.AliasNode || n.Anchor != "" {
		return false
	}
	switch n.Kind {
	case yaml.MappingNode:
		for k, v := range literalEntries(n) {
			if parent != "properties" && parent != "responses" && (strings.HasPrefix(k.Value, "x-") ||
				k.Value == "example" || k.Value == "examples" || k.Value == "default" || k.Value == "enum" || k.Value == "const") {
				continue
			}
			if k.Value == "$ref" && v.Kind == yaml.ScalarNode && v.Value == ref {
				*lines = append(*lines, k.Line)
			}
			if !referenceLines(v, ref, k.Value, depth+1, lines) {
				return false
			}
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			if !referenceLines(c, ref, "", depth+1, lines) {
				return false
			}
		}
	}
	return true
}
