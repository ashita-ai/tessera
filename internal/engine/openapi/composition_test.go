package openapi_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func composedDoc(request, response string) string {
	return fmt.Sprintf(`openapi: 3.1.0
paths:
  /records:
    post:
      requestBody:
        content:
          application/json:
            schema: %s
      responses:
        200:
          content:
            application/json:
              schema: %s
`, request, response)
}

func compareSchemas(t *testing.T, old, next string, mode domain.CompatibilityMode) *domain.DiffResult {
	t.Helper()
	diff, err := openapi.New().Diff(old, next, mode)
	if err != nil {
		t.Fatal(err)
	}
	return diff
}

func TestAlternativesKeepCommonGuarantees(t *testing.T) {
	const defs = `
components:
  schemas:
    Receipt:
      type: object
      additionalProperties: false
      required: [code, label]
      properties:
        code: {type: string}
        label: {type: string}
    Localized:
      type: object
      additionalProperties: false
      required: [locale, label, code]
      properties:
        locale: {type: string}
        label: {type: string}
        code: {type: string, enum: [translated]}
`
	const base = `{$ref: "#/components/schemas/Receipt"}`
	const localized = `{$ref: "#/components/schemas/Localized"}`
	for _, keyword := range []string{"oneOf", "anyOf"} {
		t.Run(keyword, func(t *testing.T) {
			next := composedDoc("{}", fmt.Sprintf("{%s: [%s, %s]}", keyword, base, localized)) + defs
			parsed, err := openapi.New().Parse(next)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(parsed.Operations[0].ResponseFields, []string{"code", "label", "locale"}) {
				t.Fatalf("missing possible fields: %+v", parsed.Operations[0])
			}
			old := composedDoc("{}", base) + defs
			// Non-success bodies must also be diffed, even though the operation
			// inventory intentionally only includes success response fields.
			for _, code := range []string{"200", "422"} {
				diff := compareSchemas(t, strings.Replace(old, "200:", code+":", 1), strings.Replace(next, "200:", code+":", 1), domain.CompatBackward)
				// The localized arm always returns locale, which the original
				// closed Receipt explicitly forbids. Neither code nor label was lost.
				if !diff.IsBreaking || diff.BreakingCount != 1 || diff.WarningCount != 1 || len(diff.Changes) != 2 {
					t.Fatalf("missed a closed object violation at %s: %+v", code, diff)
				}
				warning, added := diff.Changes[0], diff.Changes[1]
				if warning.Code != "RESPONSE_COMPOSITION_CHANGED" || !strings.Contains(warning.Message, keyword) || !strings.Contains(warning.Message, "overlap") ||
					added.Code != "RESPONSE_CLOSED_FIELD_ADDED" || added.FieldPath != "locale" {
					t.Fatalf("unexpected composition diff: %+v", diff)
				}
				open := func(doc string) string {
					doc = strings.ReplaceAll(doc, "additionalProperties: false", "additionalProperties: true")
					return strings.Replace(doc, "200:", code+":", 1)
				}
				permissive := compareSchemas(t, open(old), open(next), domain.CompatBackward)
				if permissive.IsBreaking || permissive.WarningCount != 1 || len(permissive.Changes) != 2 ||
					permissive.Changes[1].Code != "RESPONSE_FIELD_ADDED" || permissive.Changes[1].FieldPath != "locale" {
					t.Fatalf("reported a lost guarantee for an open object at %s: %+v", code, permissive)
				}
			}
			reordered := composedDoc("{}", fmt.Sprintf("{%s: [%s, %s]}", keyword, localized, base)) + defs
			if diff := compareSchemas(t, next, reordered, domain.CompatFull); len(diff.Changes) != 0 {
				t.Fatalf("alternative order affected diff: %+v", diff)
			}
		})
	}
}

func TestAlternativeLosses(t *testing.T) {
	const base = `{type: object, required: [name], properties: {name: {type: string, maxLength: 8}}}`
	for _, tc := range []struct {
		name, other, code string
	}{
		{"optional", `{type: object, properties: {name: {type: string, maxLength: 8}}}`, "RESPONSE_FIELD_MADE_OPTIONAL"},
		{"type", `{type: object, required: [name], properties: {name: {type: integer}}}`, "RESPONSE_TYPE_CHANGED"},
		{"missing type", `{type: object, required: [name]}`, "RESPONSE_TYPE_CHANGED"},
		{"nullable", `{type: object, required: [name], properties: {name: {type: [string, "null"], maxLength: 8}}}`, "RESPONSE_MADE_NULLABLE"},
		{"weaker bound", `{type: object, required: [name], properties: {name: {type: string, maxLength: 12}}}`, "RESPONSE_CONSTRAINT_RELAXED"},
		{"absent bound", `{type: object, required: [name], properties: {name: {type: string}}}`, "RESPONSE_CONSTRAINT_RELAXED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrap := func(body string) string {
				return composedDoc("{}", "{type: object, properties: {rows: {type: array, items: "+body+"}}}")
			}
			old, next := wrap(base), wrap("{anyOf: ["+base+", "+tc.other+"]}")
			diff := compareSchemas(t, old, next, domain.CompatBackward)
			found := slices.ContainsFunc(diff.Changes, func(ch domain.DiffChange) bool {
				return ch.Code == tc.code && ch.Operation == "POST /records" && ch.FieldPath == "rows[].name" &&
					ch.Severity == domain.SeverityBreaking && ch.Suggestion != ""
			})
			if !found {
				t.Fatalf("lost field-level break: %+v", diff)
			}
			if diff := compareSchemas(t, old, next, domain.CompatForward); diff.IsBreaking {
				t.Fatalf("unexpected forward break: %+v", diff)
			}
		})
	}

	removed := compareSchemas(t, composedDoc("{}", base), composedDoc("{}", `{oneOf: [{type: object, properties: {a: {type: integer}}}, {type: object, properties: {b: {type: string}}}]}`), domain.CompatBackward)
	if removed.BreakingCount != 1 || removed.Changes[1].Code != "RESPONSE_FIELD_REMOVED" || removed.Changes[1].FieldPath != "name" {
		t.Fatalf("actual field removal was not preserved: %+v", removed)
	}
}

func TestAllOfMergesSiblingsAndNestedConstraints(t *testing.T) {
	const defs = `
components:
  schemas:
    Base:
      type: object
      properties:
        id: {type: string, readOnly: true}
        token: {type: string, writeOnly: true}
        profile:
          type: object
          required: [name]
          properties:
            name: {type: string, minLength: 2, maxLength: 40}
            rank: {type: number, minimum: 0}
`
	const base = `{$ref: "#/components/schemas/Base"}`
	const extra = `{required: [id, token], properties: {profile: {required: [rank], properties: {name: {minLength: 1, maxLength: 12}, rank: {type: integer, minimum: 2}}}}}`
	const combined = `{required: [profile], allOf: [` + base + `, ` + extra + `]}`
	const flat = `{type: object, required: [id, token, profile], properties: {id: {type: string, readOnly: true}, token: {type: string, writeOnly: true}, profile: {type: object, required: [name, rank], properties: {name: {type: string, minLength: 2, maxLength: 12}, rank: {type: integer, minimum: 2}}}}}`
	old, next := composedDoc(flat, flat), composedDoc(combined, combined)+defs
	parsed, err := openapi.New().Parse(next)
	if err != nil {
		t.Fatal(err)
	}
	op := parsed.Operations[0]
	if !slices.Equal(op.RequestFields, []string{"profile", "profile.name", "profile.rank", "token"}) ||
		!slices.Equal(op.ResponseFields, []string{"id", "profile", "profile.name", "profile.rank"}) {
		t.Fatalf("lost or leaked fields: %+v", op)
	}
	for _, doc := range []string{next, strings.ReplaceAll(next, base+", "+extra, extra+", "+base)} {
		if diff := compareSchemas(t, old, doc, domain.CompatFull); len(diff.Changes) != 0 {
			t.Fatalf("equivalent intersection: %+v", diff)
		}
	}
	changed := strings.ReplaceAll(next, "maxLength: 12", "maxLength: 10")
	diff := compareSchemas(t, next, changed, domain.CompatBackward)
	if diff.BreakingCount != 1 || diff.Changes[0].Code != "REQUEST_CONSTRAINT_TIGHTENED" ||
		diff.Changes[0].FieldPath != "profile.name" || diff.Changes[0].OldValue != "12" || diff.Changes[0].NewValue != "10" {
		t.Fatalf("missed tighter bound: %+v", diff)
	}
}

func TestDisjunctiveRequirements(t *testing.T) {
	const props = `type: object, properties: {number: {type: integer}, text: {type: string}}`
	old := composedDoc("{"+props+"}", "{}")
	for _, keyword := range []string{"oneOf", "anyOf"} {
		narrower := composedDoc("{"+props+", "+keyword+": [{required: [text]}, {required: [number]}]}", "{}")
		for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
			diff := compareSchemas(t, old, narrower, mode)
			if len(diff.Changes) != 1 || diff.Changes[0].Code != "REQUEST_COMPOSITION_CHANGED" || diff.IsBreaking != (mode == domain.CompatBackward || mode == domain.CompatFull) {
				t.Fatalf("%s %s: %+v", keyword, mode, diff)
			}
			diff = compareSchemas(t, narrower, old, mode)
			if diff.IsBreaking != (mode == domain.CompatForward || mode == domain.CompatFull) {
				t.Fatalf("reversed %s %s: %+v", keyword, mode, diff)
			}
		}
	}
}

func TestDiscriminatorKeepsBranchConstraints(t *testing.T) {
	doc := func(red, blue int, reverse bool) string {
		arms := []string{
			fmt.Sprintf(`{type: object, required: [kind, x], properties: {kind: {const: red}, x: {type: integer, minimum: %d}}}`, red),
			fmt.Sprintf(`{type: object, required: [x, kind], properties: {kind: {type: string, enum: [blue]}, x: {type: integer, minimum: %d}}}`, blue),
		}
		if reverse {
			slices.Reverse(arms)
		}
		return composedDoc("{}", "{type: object, oneOf: ["+strings.Join(arms, ", ")+"]}")
	}
	old := doc(1, 10, false)
	if diff := compareSchemas(t, old, doc(1, 10, true), domain.CompatFull); len(diff.Changes) != 0 {
		t.Fatalf("tagged reordering: %+v", diff)
	}
	diff := compareSchemas(t, old, doc(10, 1, true), domain.CompatBackward)
	if diff.BreakingCount != 1 || !slices.ContainsFunc(diff.Changes, func(ch domain.DiffChange) bool {
		return ch.Severity == domain.SeverityBreaking && ch.Code == "RESPONSE_CONSTRAINT_RELAXED" &&
			ch.FieldPath == "x" && strings.Contains(ch.Path, `oneOf[kind="blue"]`)
	}) {
		t.Fatalf("hidden branch change: %+v", diff)
	}
}

func TestCompositionScalarDirection(t *testing.T) {
	for _, tc := range []struct {
		name, old, narrower, code string
	}{
		{"union type", `{anyOf: [{type: integer}, {type: string}]}`, `{type: string}`, "TYPE_CHANGED"},
		{"numeric subtype", `{type: number}`, `{allOf: [{type: number}, {type: integer}]}`, "TYPE_CHANGED"},
		{"nullable", `{oneOf: [{type: string}, {type: "null"}]}`, `{type: string}`, "NULLABLE_REMOVED"},
		{"minimum", `{type: number, minimum: 1}`, `{anyOf: [{type: number, minimum: 5}, {type: number, minimum: 2}]}`, "CONSTRAINT_TIGHTENED"},
		{"maximum", `{type: array, maxItems: 8}`, `{oneOf: [{type: array, maxItems: 5}, {type: array, maxItems: 2}]}`, "CONSTRAINT_TIGHTENED"},
		{"nested items", `{type: array, items: {type: string}}`, `{allOf: [{type: array}, {items: {type: string, maxLength: 20}}]}`, "CONSTRAINT_TIGHTENED"},
		{"enum intersection", `{type: string, enum: [a, b]}`, `{allOf: [{type: string, enum: [a, b]}, {enum: [b, c]}]}`, "ENUM_VALUE_REMOVED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := compareSchemas(t, composedDoc(tc.old, "{}"), composedDoc(tc.narrower, "{}"), domain.CompatBackward)
			if !slices.ContainsFunc(req.Changes, func(ch domain.DiffChange) bool {
				return ch.Code == "REQUEST_"+tc.code && ch.Severity == domain.SeverityBreaking
			}) {
				t.Fatalf("narrower request accepted: %+v", req)
			}
			resp := compareSchemas(t, composedDoc("{}", tc.old), composedDoc("{}", tc.narrower), domain.CompatBackward)
			if resp.IsBreaking {
				t.Fatalf("narrower response rejected: %+v", resp)
			}
			if tc.code != "ENUM_VALUE_REMOVED" {
				forward := compareSchemas(t, composedDoc("{}", tc.old), composedDoc("{}", tc.narrower), domain.CompatForward)
				if !forward.IsBreaking {
					t.Fatalf("missed forward break: %+v", forward)
				}
			}
		})
	}
}

func TestCompositionSafety(t *testing.T) {
	const ref = `{$ref: "#/components/schemas/Node"}`
	for _, tc := range []struct{ name, shape, want string }{
		{"empty", "{oneOf: []}", "non-empty"},
		{"non-list", "{anyOf: {type: string}}", "non-empty"},
		{"invalid arm", "{allOf: [1]}", "allOf[0]"},
		{"unresolved branch", `{oneOf: [{type: string}, {$ref: "#/missing"}]}`, "#/missing"},
		{"external branch", `{anyOf: [{$ref: "other.yaml#/external"}]}`, "other.yaml"},
		{"contradictory bounds", "{allOf: [{type: string, minLength: 5}, {maxLength: 2}]}", "above maxLength"},
		{"contradictory types", "{allOf: [{type: integer}, {type: object}]}", "incompatible"},
		{"contradictory enums", "{allOf: [{enum: [a, b]}, {const: c}]}", "no common enum"},
		{"closed extension", "{allOf: [{type: object, additionalProperties: false}, {required: [extra]}]}", "forbids"},
		{"duplicate key", "{oneOf: [{}], oneOf: [{}]}", "already defined"},
		{"alias cycle", "{allOf: [" + ref + "]}", "cyclic"},
		{"nested groups", strings.Repeat("{oneOf: [", 140) + "{}" + strings.Repeat("]}", 140), "exceeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := composedDoc("{}", ref) + "\ncomponents:\n  schemas:\n    Node: " + tc.shape
			if _, err := openapi.New().Parse(doc); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}

	const tree = `
components:
  schemas:
    Node:
      oneOf:
        - type: "null"
        - type: object
          properties:
            nodes: {type: array, items: {$ref: "#/components/schemas/Node"}}
            name: {type: string}`
	doc := composedDoc("{}", ref) + tree
	parsed, err := openapi.New().Parse(doc)
	if err != nil || !slices.Equal(parsed.Operations[0].ResponseFields, []string{"name", "nodes"}) {
		t.Fatalf("valid recursive composition: %+v, %v", parsed, err)
	}
	if diff := compareSchemas(t, doc, doc, domain.CompatFull); len(diff.Changes) != 0 {
		t.Fatalf("recursive self-diff: %+v", diff)
	}
}

func TestCompositionDoesNotMultiplyIndependentChoices(t *testing.T) {
	// Naive distribution would materialize 2^48 different objects.
	var parts []string
	for i := 0; i < 48; i++ {
		parts = append(parts, fmt.Sprintf(`{anyOf: [{required: [p%d]}, {required: [q%d]}]}`, i, i))
	}
	doc := composedDoc("{type: object, allOf: ["+strings.Join(parts, ", ")+"]}", "{}")
	parsed, err := openapi.New().Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	if count := len(parsed.Operations[0].RequestFields); count != 96 {
		t.Fatalf("expected 96 possible inputs, got %d", count)
	}
	if diff := compareSchemas(t, doc, doc, domain.CompatFull); len(diff.Changes) != 0 {
		t.Fatalf("unexpected self-diff: %+v", diff)
	}
}

func TestAllOfAndReferenceSiblings(t *testing.T) {
	const defs = "\ncomponents:\n  schemas:\n    Label: {type: string, maxLength: 100}\n"
	old := composedDoc(`{$ref: "#/components/schemas/Label"}`, "{}") + defs
	next := composedDoc(`{$ref: "#/components/schemas/Label", maxLength: 5}`, "{}") + defs
	if diff := compareSchemas(t, old, next, domain.CompatBackward); diff.BreakingCount != 1 || diff.Changes[0].Code != "REQUEST_CONSTRAINT_TIGHTENED" {
		t.Fatalf("ignored 3.1 reference sibling: %+v", diff)
	}
	old, next = strings.Replace(old, "3.1.0", "3.0.3", 1), strings.Replace(next, "3.1.0", "3.0.3", 1)
	if diff := compareSchemas(t, old, next, domain.CompatFull); len(diff.Changes) != 0 {
		t.Fatalf("unexpected 3.0 reference sibling: %+v", diff)
	}
}

func TestAlternativeOrderAndOverlap(t *testing.T) {
	const first = `{type: object, required: [a], properties: {a: {type: string}}}`
	const second = `{type: object, required: [b], properties: {b: {type: string}}}`
	old := composedDoc("{anyOf: ["+first+", "+second+"]}", "{}")
	next := composedDoc("{oneOf: ["+second+", "+first+"]}", "{}")
	diff := compareSchemas(t, old, next, domain.CompatBackward)
	if diff.WarningCount != 1 || diff.IsBreaking || !strings.Contains(diff.Changes[0].Message, "overlap") {
		t.Fatalf("changed exact-match semantics were silently discarded: %+v", diff)
	}
}

func TestEquivalentTypeSpelling(t *testing.T) {
	const old = `{type: ["null", string, number, integer]}`
	for _, next := range []string{
		`{type: [number, string, "null"]}`,
		`{oneOf: [{type: string}, {type: number}, {type: "null"}]}`,
		`{anyOf: [{type: number}, {type: integer}, {type: [string, "null"]}]}`,
	} {
		diff := compareSchemas(t, composedDoc(old, old), composedDoc(next, next), domain.CompatFull)
		if len(diff.Changes) != 0 {
			t.Fatalf("%s: %+v", next, diff)
		}
	}
	// An integer matches both operands of this oneOf, so the type-set view
	// alone cannot establish compatibility.
	diff := compareSchemas(t, composedDoc("{type: number}", "{}"), composedDoc("{oneOf: [{type: integer}, {type: number}]}", "{}"), domain.CompatBackward)
	if diff.WarningCount != 1 || diff.Changes[0].Code != "REQUEST_COMPOSITION_CHANGED" {
		t.Fatalf("overlap was silently normalized: %+v", diff)
	}
}

func TestComposedVisibility(t *testing.T) {
	const body = `{oneOf: [{type: object, required: [serverID], properties: {serverID: {type: string, readOnly: true}}}, {type: object, required: [passcode], properties: {passcode: {type: string, writeOnly: true}}}]}`
	parsed, err := openapi.New().Parse(composedDoc(body, body))
	if err != nil {
		t.Fatal(err)
	}
	if op := parsed.Operations[0]; !slices.Equal(op.RequestFields, []string{"passcode"}) || !slices.Equal(op.ResponseFields, []string{"serverID"}) {
		t.Fatalf("invisible variant field leaked: %+v", op)
	}
}

func TestCompositionExpansionWorkLimit(t *testing.T) {
	// A short reference to a long enum can otherwise bypass the schema-node
	// limit and force repeated scans and copies of the same large value set.
	const ref = `{$ref: "#/components/schemas/Palette"}`
	values := strings.Repeat("a, ", 1000) + "b"
	palette := "\ncomponents:\n  schemas:\n    Palette: {type: string, enum: [" + values + "]}\n"
	doc := composedDoc("{allOf: ["+strings.Repeat(ref+", ", 1000)+ref+"]}", "{}") + palette
	if _, err := openapi.New().Parse(doc); err == nil || !strings.Contains(err.Error(), "composition exceeds") {
		t.Fatalf("expected work limit, got %v", err)
	}
}

func TestOverlappingTypesRetainNestedBreaks(t *testing.T) {
	const old = `{type: object, properties: {amount: {type: number, minimum: 0}}}`
	const next = `{anyOf: [{type: object, properties: {amount: {type: number, minimum: -1}}}, {type: boolean}]}`
	diff := compareSchemas(t, composedDoc("{}", old), composedDoc("{}", next), domain.CompatBackward)
	if diff.BreakingCount != 2 || !slices.ContainsFunc(diff.Changes, func(ch domain.DiffChange) bool {
		return ch.Code == "RESPONSE_CONSTRAINT_RELAXED" && ch.FieldPath == "amount"
	}) {
		t.Fatalf("type change masked a nested break: %+v", diff)
	}
}

func TestNullableWrapperAndInactiveBounds(t *testing.T) {
	const old = `{type: [string, "null"], maxLength: 12}`
	const next = `{anyOf: [{allOf: [{type: string}, {maxLength: 12}, {minimum: 10}]}, {type: "null"}]}`
	if diff := compareSchemas(t, composedDoc(old, old), composedDoc(next, next), domain.CompatFull); len(diff.Changes) > 0 {
		t.Fatalf("equivalent nullable string reported as changed: %+v", diff)
	}
}
