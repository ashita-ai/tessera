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
type missingSchema struct{ ref string }

func (e *missingSchema) Error() string {
	return fmt.Sprintf("cannot resolve %q. Bundle references into a single OpenAPI document", e.ref)
}

var localSchema = regexp.MustCompile(`^#/components/schemas/[a-zA-Z0-9_.-]{1,128}$`)

// DiagnoseMissingSchema locates literal references to the same absent local
// schema in the failed document. Only a successful strict comparison of the
// remaining paths may produce provisional hints. Never resolve another file.
func DiagnoseMissingSchema(before, after string, err error, baseline bool) (lines []int, changes []domain.DiffChange, omitted int) {
	var missing *missingSchema
	if !errors.As(err, &missing) || !localSchema.MatchString(missing.ref) {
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
