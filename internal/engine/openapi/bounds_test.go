package openapi_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestExclusiveBounds(t *testing.T) {
	for _, tc := range []struct {
		name, loose, strict, key string
	}{
		{"poll interval", "{type: number, exclusiveMinimum: 0}", "{type: number, exclusiveMinimum: 1}", "minimum"},
		{"same minimum", "{type: number, minimum: 0}", "{type: number, exclusiveMinimum: 0}", "minimum"},
		{"same maximum", "{type: number, maximum: -2}", "{type: number, exclusiveMaximum: -2}", "maximum"},
		{"new maximum", "{type: integer}", "{type: integer, exclusiveMaximum: 10}", "maximum"},
		{"allOf intersection", "{type: number, maximum: 2}", "{allOf: [{type: number, exclusiveMaximum: 2}, {maximum: 2}]}", "maximum"},
		{"nullable", "{type: [number, 'null'], minimum: 2}", "{anyOf: [{type: number, exclusiveMinimum: 2}, {type: 'null'}]}", "minimum"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := composedDoc(tc.loose, tc.strict), composedDoc(tc.strict, tc.loose)
			for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatFull, domain.CompatForward, domain.CompatNone} {
				diff := compareSchemas(t, old, next, mode)
				breaking := mode == domain.CompatBackward || mode == domain.CompatFull
				if diff.IsBreaking != breaking || len(diff.Changes) != 2 ||
					diff.Changes[0].Code != "REQUEST_CONSTRAINT_TIGHTENED" || diff.Changes[1].Code != "RESPONSE_CONSTRAINT_RELAXED" {
					t.Fatalf("%s: %+v", mode, diff)
				}
				for _, ch := range diff.Changes {
					if !strings.HasSuffix(ch.Path, "."+tc.key) || ch.OldValue == ch.NewValue || (ch.Severity == domain.SeverityBreaking) != breaking {
						t.Errorf("%s: %+v", mode, ch)
					}
				}
				reverse := compareSchemas(t, next, old, mode)
				if reverse.IsBreaking != (mode == domain.CompatForward || mode == domain.CompatFull) {
					t.Errorf("reverse %s: %+v", mode, reverse)
				}
			}
		})
	}
}

func TestAdjacentWideBounds(t *testing.T) {
	for _, tc := range []struct{ key, loose, strict string }{
		{"maximum", "9223372036854775807", "9223372036854775806"},
		{"minimum", "-9223372036854775808", "-9223372036854775807"},
		{"maximum", "18446744073709551615", "18446744073709551614"},
	} {
		schema := "{type: integer, " + tc.key + ": "
		loose, strict := schema+tc.loose+"}", schema+tc.strict+"}"
		diff := compareSchemas(t, composedDoc(loose, strict), composedDoc(strict, loose), domain.CompatBackward)
		if diff.BreakingCount != 2 || len(diff.Changes) != 2 {
			t.Errorf("%+v: %+v", tc, diff)
			continue
		}
		req, resp := diff.Changes[0], diff.Changes[1]
		if req.OldValue != tc.loose || req.NewValue != tc.strict || resp.OldValue != tc.strict || resp.NewValue != tc.loose {
			t.Errorf("%+v: %+v", tc, diff.Changes)
		}
	}
}

func TestEquivalentNumericRanges(t *testing.T) {
	for _, tc := range [][2]string{
		{"{type: integer, maximum: 18446744073709551614}", "{type: integer, exclusiveMaximum: 18446744073709551615}"},
		{"{type: integer, minimum: -9223372036854775807}", "{type: integer, exclusiveMinimum: -9223372036854775808}"},
		{"{type: string}", "{type: string, minLength: -0.0}"},
		{"{type: integer, minimum: 1}", "{type: integer, exclusiveMinimum: 0}"},
		{"{type: integer, maximum: -3}", "{type: integer, exclusiveMaximum: -2}"},
		{"{type: integer, minimum: -1.2}", "{type: integer, exclusiveMinimum: -1.1}"},
		{"{type: number, minimum: 2}", "{type: number, minimum: 2, exclusiveMinimum: 1}"},
		{"{type: number, exclusiveMaximum: 2}", "{type: number, maximum: 3, exclusiveMaximum: 2}"},
		{"{type: number, minimum: 0, exclusiveMinimum: true}", "{type: number, exclusiveMinimum: 0}"},
	} {
		old := composedDoc(tc[0], tc[0])
		if strings.Contains(old, "exclusiveMinimum: true") {
			old = strings.Replace(old, "3.1.0", "3.0.3", 1)
		}
		diff := compareSchemas(t, old, composedDoc(tc[1], tc[1]), domain.CompatFull)
		if len(diff.Changes) != 0 {
			t.Errorf("%v: %+v", tc, diff.Changes)
		}
	}
}

func TestLegacyExclusiveBounds(t *testing.T) {
	for _, doc := range []string{
		"swagger: '2.0'\npaths: {/wait: {get: {parameters: [{in: query, name: interval, type: number, maximum: 10}]}}}",
		strings.Replace(composedDoc("{type: number, maximum: 10}", "{}"), "3.1.0", "3.0.3", 1),
	} {
		diff := compareSchemas(t, doc, strings.Replace(doc, "maximum: 10", "maximum: 10, exclusiveMaximum: true", 1), domain.CompatBackward)
		if diff.BreakingCount != 1 || diff.Changes[0].NewValue != "10 (exclusive)" {
			t.Errorf("expected exclusive upper limit: %+v", diff.Changes)
		}
	}
}

func TestRejectInvalidBounds(t *testing.T) {
	for _, schema := range []string{
		"{type: number, exclusiveMinimum: true}",
		"{allOf: [{type: integer, minimum: 9223372036854775807}, {maximum: 9223372036854775806}]}",
		"{type: number, minimum: invalid, exclusiveMinimum: 1}",
		"{type: number, exclusiveMaximum: .inf}",
		"{allOf: [{type: number, minimum: 0}, {exclusiveMaximum: 0}]}",
		"{allOf: [{type: integer, exclusiveMinimum: 0}, {exclusiveMaximum: 1}]}",
	} {
		if _, err := openapi.New().Parse(composedDoc(schema, "{}")); err == nil {
			t.Errorf("accepted %s", schema)
		}
	}
}

func TestFlatAndComposedBoundsRejectTheSameEmptyRanges(t *testing.T) {
	for _, tc := range []struct{ kind, min, max, lower, upper string }{
		{"integer", "minimum: 1.25", "maximum: 1.75", "minimum", "maximum"},
		{"integer", "exclusiveMinimum: -1", "exclusiveMaximum: 0", "minimum", "maximum"},
		{"integer", "minimum: 18446744073709551615", "maximum: 18446744073709551614", "minimum", "maximum"},
		{"number", "minimum: 0", "exclusiveMaximum: 0", "minimum", "maximum"},
		{"string", "minLength: 5", "maxLength: 3", "minLength", "maxLength"},
		{"object", "minProperties: 10", "maxProperties: 9", "minProperties", "maxProperties"},
		{"array", "minItems: 1", "maxItems: 0", "minItems", "maxItems"},
	} {
		for _, shape := range []string{
			"{type: " + tc.kind + ", " + tc.min + ", " + tc.max + "}",
			"{allOf: [{type: " + tc.kind + ", " + tc.min + "}, {" + tc.max + "}]}",
		} {
			for _, doc := range []string{composedDoc(shape, "{}"), composedDoc("{}", shape)} {
				_, err := openapi.New().Parse(doc)
				var empty *openapi.EmptyRangeError
				if !errors.As(err, &empty) || empty.Lower != tc.lower || empty.Upper != tc.upper {
					t.Errorf("expected empty range in %s: %v", shape, err)
				}
			}
		}
	}
}

func TestBoundsKeepSatisfiableSchemas(t *testing.T) {
	for _, shape := range []string{
		"{type: integer, minimum: -1.75, maximum: -1}",
		"{type: number, minimum: 1.25, maximum: 1.75}",
		"{type: number, minimum: -2, maximum: -2}",
		"{type: string, minLength: 0, maxLength: 0}",
		"{type: array, minItems: 4, maxItems: 4}",
		"{type: object, minProperties: 0, maxProperties: 0}",
		"{type: [string, 'null'], minLength: 5, maxLength: 3}",
		"{type: [number, string], minimum: 2, maximum: 1}",
		"{type: boolean, minLength: 5, maxLength: 3}",
		"{minLength: 5, maxLength: 3}",
	} {
		if _, err := openapi.New().Parse(composedDoc(shape, shape)); err != nil {
			t.Errorf("unexpected empty range in %s: %v", shape, err)
		}
	}
}

func TestBoundCardinalityAndExclusiveLimitVersions(t *testing.T) {
	for _, bound := range []string{"minItems: -1", "maxItems: 1.2", "minLength: -1", "maxLength: 0.75", "minProperties: 1.9", "maxProperties: -4"} {
		if _, err := openapi.New().Parse(composedDoc("{"+bound+"}", "{}")); err == nil || !strings.Contains(err.Error(), "nonnegative integer") {
			t.Errorf("accepted %s: %v", bound, err)
		}
	}
	raw := composedDoc("{type: number, minimum: 2, maximum: 2, exclusiveMinimum: true}", "{}")
	doc := strings.Replace(raw, "openapi: 3.1.0", "openapi: 3.0.3", 1)
	var empty *openapi.EmptyRangeError
	if _, err := openapi.New().Parse(doc); !errors.As(err, &empty) {
		t.Fatalf("accepted empty 3.0 range: %v", err)
	}
}

func TestOnlyAdmissibleMultiplesSatisfyBounds(t *testing.T) {
	for _, tc := range []struct {
		shape string
		empty bool
	}{
		{"{type: integer, minimum: 2, maximum: 2, multipleOf: 1.5}", true},
		{"{type: number, exclusiveMinimum: -0.5, exclusiveMaximum: 0, multipleOf: 0.5}", true},
		{"{type: integer, minimum: -11, maximum: -7, multipleOf: 6}", true},
		{"{allOf: [{type: number, minimum: 2, maximum: 5, multipleOf: 2}, {multipleOf: 3}]}", true},
		{"{type: integer, minimum: -12, maximum: -7, multipleOf: 6}", false},
		{"{type: number, minimum: 1.2, maximum: 1.2, multipleOf: 0.3}", false},
		{"{type: number, minimum: -0.1, maximum: 0.1, multipleOf: 99}", false},
		{"{type: [integer, 'null'], minimum: 2, maximum: 2, multipleOf: 1.5}", false},
	} {
		_, err := openapi.New().Parse(composedDoc(tc.shape, "{}"))
		var typed *openapi.EmptyRangeError
		if tc.empty && (!errors.As(err, &typed) || !typed.Step) || !tc.empty && err != nil {
			t.Errorf("%s: %v", tc.shape, err)
		}
	}
}
