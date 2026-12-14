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

func TestRequiredDictionaryKeyUsesEffectiveValue(t *testing.T) {
	const dictionary = "{type: object, required: [score], additionalProperties: {type: string}}"
	override := func(kind string) string {
		return "{type: object, required: [score], properties: {score: {type: " + kind + "}}, additionalProperties: {type: string}}"
	}
	implicit := composedDoc(dictionary, dictionary)
	same := composedDoc(override("string"), override("string"))
	different := composedDoc(override("integer"), override("integer"))
	for _, equivalent := range []string{implicit, same} {
		if d := compareSchemas(t, implicit, equivalent, domain.CompatFull); len(d.Changes) != 0 {
			t.Fatalf("naming a key without changing its type: %+v", d.Changes)
		}
	}
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
		check := func(before, after, from, to string) {
			t.Helper()
			d := compareSchemas(t, before, after, mode)
			if len(d.Changes) != 2 || d.IsBreaking != (mode != domain.CompatNone) {
				t.Fatalf("%s %s to %s: %+v", mode, from, to, d)
			}
			for i, code := range []string{"REQUEST_TYPE_CHANGED", "RESPONSE_TYPE_CHANGED"} {
				ch := d.Changes[i]
				if ch.Code != code || ch.FieldPath != "score" || ch.OldValue != from || ch.NewValue != to ||
					(ch.Severity == domain.SeverityBreaking) != (mode != domain.CompatNone) {
					t.Fatalf("%s expected %s %s to %s: %+v", mode, code, from, to, ch)
				}
			}
		}
		check(implicit, different, "string", "integer")
		check(different, implicit, "integer", "string")
	}
}

func TestRequiredDictionaryKeyValidation(t *testing.T) {
	const implicit = "{type: object, required: [code], additionalProperties: {type: string, pattern: '^abc'}}"
	const explicit = "{type: object, required: [code], additionalProperties: {type: string, pattern: '^abc'}, properties: {code: {type: string}}}"
	d := compareSchemas(t, composedDoc(explicit, implicit), composedDoc(implicit, explicit), domain.CompatBackward)
	if d.BreakingCount != 2 || len(d.Changes) != 2 || d.Changes[0].Code != "REQUEST_PATTERN_ADDED" || d.Changes[1].Code != "RESPONSE_PATTERN_REMOVED" {
		t.Fatalf("ignored pattern on dictionary value: %+v", d.Changes)
	}
	optional := strings.Replace(implicit, "required: [code], ", "", 1)
	d = compareSchemas(t, composedDoc(implicit, optional), composedDoc(optional, implicit), domain.CompatBackward)
	if d.IsBreaking || len(d.Changes) != 2 {
		t.Fatalf("accepting an omitted input and guaranteeing a response key should be compatible: %+v", d.Changes)
	}
}

func TestNestedRequiredDictionaryValuesComparedOnce(t *testing.T) {
	nested := func(leaf string) string {
		for range 6 {
			leaf = "{type: object, required: [a, b], additionalProperties: " + leaf + "}"
		}
		return composedDoc("{}", leaf)
	}
	old, next := nested("{type: string}"), nested("{type: integer}")
	d := compareSchemas(t, old, next, domain.CompatBackward)
	if d.BreakingCount != 1 || len(d.Changes) != 1 || d.Changes[0].FieldPath != "*.*.*.*.*.*" {
		t.Fatalf("expected one wildcard comparison, got %d changes", len(d.Changes))
	}
}

func TestDottedKeyOnClosedResponseKeepsEnclosingScope(t *testing.T) {
	const closed = "{type: object, additionalProperties: false, properties: {score: {type: integer}}}"
	for _, tc := range []struct{ shape, scope string }{
		{closed, "*"},
		{"{type: object, properties: {report: " + closed + "}}", "report.*"},
	} {
		next := strings.Replace(tc.shape, "score:", "x.extra: {type: string}, score:", 1)
		d := compareSchemas(t, composedDoc("{}", tc.shape), composedDoc("{}", next), domain.CompatBackward)
		if d.BreakingCount != 1 || len(d.Changes) != 1 {
			t.Fatalf("unexpected changes: %+v", d.Changes)
		}
		ch := d.Changes[0]
		if ch.Code != "RESPONSE_CLOSED_FIELD_ADDED" || ch.FieldPath != tc.scope || !strings.HasSuffix(ch.Path, ".x.extra") || !strings.Contains(ch.Message, "x.extra") {
			t.Fatalf("lost literal key or narrowed affected callers: %+v", ch)
		}
	}
}

func TestLargeDictionaryChangesKeepConservativeScope(t *testing.T) {
	var keys []string
	for i := range 64 {
		keys = append(keys, strings.Repeat("k", 520+i)+": {}")
	}
	const changed = "{type: object, properties: {one: {type: string}, two: {type: string}}}"
	schema := "{type: object, properties: {" + strings.Join(keys, ", ") + "}, additionalProperties: " + changed + "}"
	next := strings.ReplaceAll(schema, "type: string", "type: integer")
	diff := compareSchemas(t, composedDoc("{}", schema), composedDoc("{}", next), domain.CompatBackward)
	if diff.BreakingCount != 2 {
		t.Fatalf("expected two changes, got %d", diff.BreakingCount)
	}
	for _, ch := range diff.Changes {
		if len(ch.ExcludedKeys) != 0 {
			t.Fatal("duplicated large sets of property names across changes")
		}
	}
}
