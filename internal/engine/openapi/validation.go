package openapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// allOf accumulates restrictions. For alternatives, only promises shared by
// every arm admitting that instance type survive the projection.
func combinePatterns(parts []*schema, alternatives bool) map[string]bool {
	var patterns map[string]bool
	for _, part := range parts {
		if part.types&stringType == 0 {
			continue
		}
		if alternatives && len(part.patterns) == 0 {
			return nil
		}
		if patterns == nil {
			patterns = maps.Clone(part.patterns)
		} else if alternatives {
			for pattern := range patterns {
				if !part.patterns[pattern] {
					delete(patterns, pattern)
				}
			}
			if len(patterns) == 0 {
				return nil
			}
		} else {
			maps.Copy(patterns, part.patterns)
		}
	}
	return patterns
}

func addsPatterns(old, next map[string]bool) bool {
	for p := range next {
		if !old[p] {
			return true
		}
	}
	return false
}

func describePatterns(set map[string]bool) string {
	if len(set) == 0 {
		return "unrestricted"
	}
	encoded, _ := json.Marshal(sortedKeys(set))
	return string(encoded)
}

func diffPatterns(op, loc, field, dir string, old, next *schema, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	if old.types&next.types&stringType == 0 {
		return
	}
	added, removed := addsPatterns(old.patterns, next.patterns), addsPatterns(next.patterns, old.patterns)
	if !added && !removed {
		return
	}
	action := "removed"
	severity := engine.DirectionalSeverity(mode, (dir == "request") == added)
	message := fmt.Sprintf("String patterns at %s changed", loc)
	if added && removed {
		// JSON Schema uses ECMAScript expressions. A textual replacement is
		// not proof that either language is a subset of the other.
		action = "changed"
		severity = domain.SeverityWarning
		message += ". Test values against both versions to check whether the accepted strings differ."
	} else if added {
		action = "added"
		message = fmt.Sprintf("Added a string pattern requirement at %s", loc)
	} else {
		message = fmt.Sprintf("Removed a string pattern requirement at %s", loc)
	}
	*changes = append(*changes, domain.DiffChange{
		Code: strings.ToUpper(dir + "_pattern_" + action), Operation: op, Direction: dir,
		Path: op + "." + loc + ".pattern", FieldPath: field, Severity: severity, Message: message,
		OldValue: describePatterns(old.patterns), NewValue: describePatterns(next.patterns),
	})
}

func diffUniqueItems(op, loc, field, dir string, old, next *schema, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	if old.types&next.types&arrayType == 0 || old.uniqueItems == next.uniqueItems {
		return
	}
	looser, action := next, "removed"
	if next.uniqueItems {
		looser, action = old, "added"
	}
	if limit, ok := looser.bounds["maxItems"]; ok && limit.compare(bound{Value: "2"}) < 0 {
		return // Duplicates were already impossible.
	}
	*changes = append(*changes, domain.DiffChange{
		Code: strings.ToUpper(dir + "_unique_items_" + action), Operation: op, Direction: dir,
		Path: op + "." + loc + ".uniqueItems", FieldPath: field,
		Severity: engine.DirectionalSeverity(mode, (dir == "request") == next.uniqueItems),
		Message:  fmt.Sprintf("Array uniqueness requirement %s at %s", action, loc),
		OldValue: strconv.FormatBool(old.uniqueItems), NewValue: strconv.FormatBool(next.uniqueItems),
	})
}
