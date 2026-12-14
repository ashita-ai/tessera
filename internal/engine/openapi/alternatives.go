package openapi

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

type choice struct {
	kind string
	arms []*schema
	key  string
}

// A union of bare types is exact unless a oneOf can match two arms.
// A nullable wrapper around one non-null schema is similarly unambiguous.
func simpleTypeUnion(kind string, raw []any, arms []*schema) bool {
	if len(arms) == 2 {
		for i, arm := range arms {
			other := arms[1-i]
			if arm.types == nullType && len(asMap(raw[i])) == 1 && other.types&nullType == 0 && len(other.choices) == 0 {
				return true
			}
		}
	}
	var seen typeSet
	for i, arm := range arms {
		obj := asMap(raw[i])
		if len(obj) != 1 || obj["type"] == nil || (kind == "oneOf" && seen&arm.types != 0) {
			return false
		}
		seen |= arm.types
	}
	return true
}

// Ignore alternative order, reference names and documentation. Fingerprint the
// compared shape of each arm so swapping constraints between variants remains
// visible even when their aggregate bounds are unchanged.
func newChoice(kind string, arms []*schema) *choice {
	keys := make([]string, len(arms))
	for i, arm := range arms {
		keys[i] = arm.signature()
	}
	slices.Sort(keys)
	return &choice{kind: kind, arms: arms, key: kind + strings.Join(keys, "")}
}

func (s *schema) choiceKeys() []string {
	keys := make([]string, len(s.choices))
	for i, c := range s.choices {
		keys[i] = c.key
	}
	slices.Sort(keys)
	return keys
}

func (s *schema) signature() string {
	if s == nil {
		return ""
	}
	if s.digest == "" {
		props := map[string]string{}
		for name, child := range s.fields() {
			props[name] = child.signature()
		}
		value, _ := json.Marshal([]any{s.types, s.bounds, s.multipleOf, s.patterns, s.uniqueItems, s.enum, s.required, s.closed, props, s.items.signature(), s.additional.signature(), s.choiceKeys()})
		sum := sha256.Sum256(value)
		s.digest = fmt.Sprintf("%x", sum)
	}
	return s.digest
}

// Same-valued, required, singleton tags prove which alternatives correspond.
// Neither declaration order nor a shared component name is sufficient.
func taggedArms(arms []*schema, name string) map[string]*schema {
	tagged := map[string]*schema{}
	for _, arm := range arms {
		field := arm.properties[name]
		if arm.types != objectType || !arm.required[name] || field == nil || field.hidden || len(field.enum) != 1 {
			return nil
		}
		for value := range field.enum {
			if tagged[value] != nil {
				return nil
			}
			tagged[value] = arm
		}
	}
	return tagged
}

// Only compare arms directly for standalone groups with identical sets of
// distinct tags. A sibling constraint can mask a branch-local change.
func diffTagged(op, loc, fieldPath string, old, next *schema, request bool, mode domain.CompatibilityMode, changes *[]domain.DiffChange) bool {
	if !old.directChoice || !next.directChoice {
		return false
	}
	before, after := old.choices[0], next.choices[0]
	for _, name := range sortedKeys(old.required) {
		if !next.required[name] {
			continue
		}
		a, b := taggedArms(before.arms, name), taggedArms(after.arms, name)
		if a == nil || b == nil || !slices.Equal(sortedKeys(a), sortedKeys(b)) {
			continue
		}
		for _, key := range sortedKeys(a) {
			path := fmt.Sprintf("%s.%s[%s=%s]", loc, after.kind, name, key)
			diffSchema(op, path, fieldPath, a[key], b[key], request, mode, changes)
		}
		return true
	}
	return false
}

// The intersection of required fields loses constraints such as “supply
// either A or B”. Check whether a previous minimal set of inputs no longer
// satisfies any branch. Ordinary requiredness changes are handled per field.
// This is not a proof of inclusion: more complex combinations, overlapping
// oneOf operands and very large groups receive an explicit review warning.
func excludesAlternative(target, source *schema) bool {
	if len(target.choices) == 0 || len(source.choices) > 1 || target.types&source.types&objectType == 0 {
		return false
	}
	from := []*schema{source}
	if len(source.choices) == 1 {
		from = source.choices[0].arms
	}
	budget := 50_000
	for _, previous := range from {
		if previous.types&objectType == 0 {
			continue
		}
		for _, group := range target.choices {
			covered := false
		arms:
			for _, candidate := range group.arms {
				budget -= 1 + len(candidate.required)
				if budget < 0 {
					return false
				}
				if candidate.types&objectType == 0 {
					continue
				}
				for name := range candidate.required {
					if field := target.properties[name]; field != nil && field.hidden {
						continue
					}
					if !target.required[name] && !source.required[name] && !previous.required[name] {
						continue arms
					}
				}
				covered = true
				break
			}
			if !covered {
				return true
			}
		}
	}
	return false
}

func (s *schema) describeChoices() string {
	if len(s.choices) == 0 {
		return "a single schema"
	}
	groups := make([]string, len(s.choices))
	for i, group := range s.choices {
		groups[i] = fmt.Sprintf("%s with %d alternatives", group.kind, len(group.arms))
	}
	slices.Sort(groups)
	return strings.Join(groups, " and ")
}

func diffChoices(op, loc, fieldPath, dir string, old, next *schema, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	if slices.Equal(old.choiceKeys(), next.choiceKeys()) {
		return
	}
	from, to := old.describeChoices(), next.describeChoices()
	label := from
	if from != to {
		label += " to " + to
	}
	severity := domain.SeverityWarning
	reason := "Test each alternative. Common constraints cannot establish branch overlap or how fields vary together."
	var suggestion string
	lost, gained := excludesAlternative(next, old), excludesAlternative(old, next)
	if lost || gained {
		severity = domain.SeverityBreaking
		if lost != gained {
			severity = engine.DirectionalSeverity(mode, (dir == "request") == lost)
		}
		reason = "A combination of required fields allowed by one version satisfies no alternative in the other."
		if severity == domain.SeverityBreaking {
			suggestion = "Keep accepting existing field combinations while clients migrate. Exercise every alternative against both server versions."
			if dir == "response" {
				suggestion = "Return field combinations that both client versions accept. Test each alternative with both decoders."
			}
		}
	}
	*changes = append(*changes, domain.DiffChange{
		Code: strings.ToUpper(dir) + "_COMPOSITION_CHANGED", Operation: op,
		Path: op + "." + loc, FieldPath: fieldPath, Direction: dir,
		OldValue: from, NewValue: to, Severity: severity, Suggestion: suggestion,
		Message: fmt.Sprintf("Schema alternatives changed at %s on %s (%s). %s", loc, op, label, reason),
	})
}
