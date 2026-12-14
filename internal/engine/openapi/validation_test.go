package openapi_test

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestValidationDirection(t *testing.T) {
	for _, tc := range []struct{ name, base, constrained, keyword, code string }{
		{"string ID", "{type: [string, integer]}", "{type: [string, integer], pattern: '^[0-9]+$'}", "pattern", "PATTERN"},
		{"nullable", "{type: [string, 'null']}", "{anyOf: [{type: string, pattern: '^x'}, {type: 'null'}]}", "pattern", "PATTERN"},
		{"allOf pattern", "{type: string, pattern: '^A'}", "{allOf: [{type: string, pattern: '^A'}, {pattern: 'Z$'}]}", "pattern", "PATTERN"},
		{"array", "{type: array}", "{type: array, uniqueItems: true}", "uniqueItems", "UNIQUE_ITEMS"},
		{"allOf array", "{type: array, uniqueItems: false}", "{allOf: [{uniqueItems: true}, {type: array}]}", "uniqueItems", "UNIQUE_ITEMS"},
		{"nullable array", "{type: [array, 'null']}", "{anyOf: [{type: array, uniqueItems: true}, {type: 'null'}]}", "uniqueItems", "UNIQUE_ITEMS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrap := func(schema string) string {
				return "{type: object, properties: {item: " + schema + "}}"
			}
			before := composedDoc(wrap(tc.base), wrap(tc.constrained))
			after := composedDoc(wrap(tc.constrained), wrap(tc.base))
			for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
				diff := compareSchemas(t, before, after, mode)
				breaking := mode == domain.CompatBackward || mode == domain.CompatFull
				if diff.IsBreaking != breaking || len(diff.Changes) != 2 ||
					diff.Changes[0].Code != "REQUEST_"+tc.code+"_ADDED" ||
					diff.Changes[1].Code != "RESPONSE_"+tc.code+"_REMOVED" {
					t.Fatalf("%s: %+v", mode, diff)
				}
				for _, ch := range diff.Changes {
					if ch.FieldPath != "item" || !strings.HasSuffix(ch.Path, ".item."+tc.keyword) ||
						ch.OldValue == ch.NewValue || (ch.Severity == domain.SeverityBreaking) != breaking || (breaking && ch.Suggestion == "") {
						t.Fatalf("%s: %+v", mode, ch)
					}
				}
				if reverse := compareSchemas(t, after, before, mode); reverse.IsBreaking != (mode == domain.CompatForward || mode == domain.CompatFull) {
					t.Fatalf("reverse %s: %+v", mode, reverse)
				}
			}
		})
	}
}

func TestValidationIgnoresInapplicableAndEquivalentRules(t *testing.T) {
	for _, tc := range [][2]string{
		{"{type: integer}", "{type: integer, pattern: '^abc', uniqueItems: true}"},
		{"{type: string}", "{type: string, pattern: ''}"},
		{"{type: array}", "{type: array, uniqueItems: false}"},
		{"{type: array, maxItems: 1}", "{type: array, maxItems: 1, uniqueItems: true}"},
		{"{type: string, pattern: '^a'}", "{allOf: [{type: string, pattern: '^a'}, {pattern: '^a'}]}"},
		{"{allOf: [{pattern: 'x'}, {pattern: 'y'}]}", "{allOf: [{pattern: 'y'}, {pattern: 'x'}]}"},
	} {
		diff := compareSchemas(t, composedDoc(tc[0], tc[0]), composedDoc(tc[1], tc[1]), domain.CompatFull)
		if len(diff.Changes) != 0 {
			t.Errorf("%v: %+v", tc, diff.Changes)
		}
	}
}

func TestPatternReplacementRequiresExamples(t *testing.T) {
	// A lookahead is valid in ECMAScript. Do not execute it as a Go expression.
	diff := compareSchemas(t, composedDoc("{type: string, pattern: '^a'}", "{}"), composedDoc("{type: string, pattern: '^(?=a)'}", "{}"), domain.CompatFull)
	if diff.IsBreaking || diff.WarningCount != 1 || diff.Changes[0].Code != "REQUEST_PATTERN_CHANGED" {
		t.Fatalf("unproven replacement: %+v", diff)
	}
}

func TestAlternativeValidationGuarantees(t *testing.T) {
	for _, tc := range [][2]string{
		{"{type: string, pattern: 'a'}", "{anyOf: [{type: string, pattern: 'a'}, {type: string}]}"},
		{"{type: array, uniqueItems: true}", "{anyOf: [{type: array}, {type: array, uniqueItems: true}]}"},
	} {
		diff := compareSchemas(t, composedDoc("{}", tc[0]), composedDoc("{}", tc[1]), domain.CompatBackward)
		if diff.BreakingCount != 1 || !strings.HasSuffix(diff.Changes[len(diff.Changes)-1].Code, "_REMOVED") {
			t.Errorf("%v: %+v", tc, diff)
		}
	}
}

func TestMalformedValidation(t *testing.T) {
	for _, schema := range []string{"{type: array, uniqueItems: 1}", "{type: string, pattern: 1}"} {
		if _, err := openapi.New().Parse(composedDoc(schema, "{}")); err == nil {
			t.Errorf("accepted %s", schema)
		}
	}
}
