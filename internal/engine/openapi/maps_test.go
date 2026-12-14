package openapi_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestDictionaryValueCompatibility(t *testing.T) {
	const values = `{type: object, properties: {scores: {type: object, additionalProperties: {type: string}}}}`
	nums := strings.Replace(values, "type: string", "type: integer", 1)
	for _, dir := range []string{"request", "response"} {
		t.Run(dir, func(t *testing.T) {
			var old, next string
			if dir == "request" {
				old, next = composedDoc(values, "{}"), composedDoc(nums, "{}")
			} else {
				old, next = composedDoc("{}", values), composedDoc("{}", nums)
			}
			d := compareSchemas(t, old, next, domain.CompatBackward)
			if !d.IsBreaking || len(d.Changes) != 1 || d.Changes[0].FieldPath != "scores.*" || d.Changes[0].Direction != dir {
				t.Fatalf("wrong value scope: %+v", d.Changes)
			}
		})
	}
}

func TestAdditionalPropertiesDirection(t *testing.T) {
	shapes := []string{
		"{type: object, additionalProperties: false}",
		"{type: object, additionalProperties: {type: integer}}",
		"{type: object, additionalProperties: {type: number}}",
		"{type: object}",
	}
	for i, old := range shapes {
		for j, next := range shapes {
			for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
				req := compareSchemas(t, composedDoc(old, "{}"), composedDoc(next, "{}"), mode)
				resp := compareSchemas(t, composedDoc("{}", old), composedDoc("{}", next), mode)
				want := func(tightening bool) bool {
					return i != j && (mode == domain.CompatFull || mode == domain.CompatBackward && tightening || mode == domain.CompatForward && !tightening)
				}
				if req.IsBreaking != want(i > j) || resp.IsBreaking != want(i < j) {
					t.Fatalf("%s to %s (%s) request=%+v response=%+v", old, next, mode, req.Changes, resp.Changes)
				}
			}
		}
	}
	for _, equiv := range []string{"true", "{}"} {
		diff := compareSchemas(t, composedDoc(shapes[3], "{}"), composedDoc("{type: object, additionalProperties: "+equiv+"}", "{}"), domain.CompatFull)
		if len(diff.Changes) != 0 {
			t.Fatal(diff.Changes)
		}
	}
}

func TestComposedDictionaryAndReferences(t *testing.T) {
	const value = `{type: array, items: {type: object, properties: {cost: {type: number}, name: {type: string}}}}`
	doc := composedDoc("{}", `{allOf: [{type: object}, {additionalProperties: {$ref: '#/components/schemas/Rows'}}]}`) + "components:\n  schemas:\n    Rows: " + value + "\n"
	parsed, err := openapi.New().Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(parsed.Operations[0].ResponseFields, "*[].cost") {
		t.Fatal(parsed.Operations)
	}
	next := strings.Replace(doc, "cost: {type: number}, ", "", 1)
	d := compareSchemas(t, doc, next, domain.CompatBackward)
	if !d.IsBreaking || len(d.Changes) != 1 || d.Changes[0].FieldPath != "*[].cost" {
		t.Fatal(d.Changes)
	}
	for _, bad := range []string{"null", "[foo]", "bad", "{$ref: '#/components/schemas/Missing'}"} {
		if _, err := openapi.New().Parse(composedDoc("{}", "{type: object, additionalProperties: "+bad+"}")); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestDictionaryAlternativeSemantics(t *testing.T) {
	const open = "{type: object}"
	const typed = "{type: object, additionalProperties: {type: number}}"
	// The unbounded arm of a union still accepts any dictionary value.
	union := "{anyOf: [" + open + ", " + typed + "]}"
	diff := compareSchemas(t, composedDoc(union, open), composedDoc(union, open), domain.CompatFull)
	if diff.IsBreaking || len(diff.Changes) != 0 {
		t.Fatal(diff.Changes)
	}
	if _, err := openapi.New().Parse(composedDoc(open, "{allOf: ["+typed+", {properties: {count: {type: string}}, required: [count]}]}")); err == nil {
		t.Fatal("required field conflicts with sibling map constraint")
	}
}

func TestNamedKeyOverridesDictionaryValue(t *testing.T) {
	for _, rule := range []string{"false", "{type: integer}"} {
		old := "{type: object, additionalProperties: " + rule + "}"
		next := "{type: object, properties: {featured: {type: string}}, additionalProperties: " + rule + "}"
		d := compareSchemas(t, composedDoc("{}", old), composedDoc("{}", next), domain.CompatBackward)
		if !slices.ContainsFunc(d.Changes, func(c domain.DiffChange) bool {
			return c.FieldPath == "featured" && c.Severity == domain.SeverityBreaking
		}) {
			t.Fatalf("previous rule %s was ignored: %+v", rule, d.Changes)
		}
	}
}
