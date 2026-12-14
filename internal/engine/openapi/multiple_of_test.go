package openapi_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestMultipleOfDirection(t *testing.T) {
	for _, tc := range []struct {
		name, loose, strict, from, to string
	}{
		{"decimal", "{type: number, multipleOf: 0.01}", "{type: number, multipleOf: 0.05}", "0.01", "0.05"},
		{"new rule", "{type: number}", "{type: number, multipleOf: 1}", "unrestricted", "1"},
		{"integer", "{type: integer, multipleOf: 0.75}", "{type: integer, multipleOf: 6}", "3", "6"},
		{"nullable", "{type: [number, 'null']}", "{anyOf: [{type: number, multipleOf: 0.5}, {type: 'null'}]}", "unrestricted", "0.5"},
		{"composed", "{type: number, multipleOf: 0.1}", "{allOf: [{type: number, multipleOf: 0.1}, {multipleOf: 0.25}]}", "0.1", "0.5"},
		{"large integer", "{type: integer}", "{type: integer, multipleOf: 18446744073709551615}", "unrestricted", "18446744073709551615"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrap := func(s string) string {
				return "{type: object, properties: {amount: " + s + "}}"
			}
			old := composedDoc(wrap(tc.loose), wrap(tc.strict))
			next := composedDoc(wrap(tc.strict), wrap(tc.loose))
			for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
				d := compareSchemas(t, old, next, mode)
				breaks := mode == domain.CompatBackward || mode == domain.CompatFull
				if d.IsBreaking != breaks || len(d.Changes) != 2 {
					t.Fatalf("%s: unexpected verdict: %+v", mode, d)
				}
				req, resp := d.Changes[0], d.Changes[1]
				if req.Code != "REQUEST_CONSTRAINT_TIGHTENED" || req.Direction != "request" || req.OldValue != tc.from || req.NewValue != tc.to ||
					resp.Code != "RESPONSE_CONSTRAINT_RELAXED" || resp.Direction != "response" || resp.OldValue != tc.to || resp.NewValue != tc.from {
					t.Fatalf("%s: expected %s to %s: %+v", mode, tc.from, tc.to, d.Changes)
				}
				for _, ch := range d.Changes {
					if ch.Operation != "POST /records" || ch.FieldPath != "amount" || !strings.HasSuffix(ch.Path, ".amount.multipleOf") ||
						(ch.Severity == domain.SeverityBreaking) != breaks || (ch.Suggestion != "") != breaks {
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

func TestMultipleOfPartialOverlap(t *testing.T) {
	for _, steps := range [][2]string{{"2", "3"}, {"0.1", "0.15"}, {"9223372036854775806", "9223372036854775807"}} {
		doc := func(step string) string {
			schema := "{type: number, multipleOf: " + step + "}"
			return composedDoc(schema, schema)
		}
		for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
			d := compareSchemas(t, doc(steps[0]), doc(steps[1]), mode)
			if len(d.Changes) != 2 || d.Changes[0].Code != "REQUEST_CONSTRAINT_CHANGED" || d.Changes[1].Code != "RESPONSE_CONSTRAINT_CHANGED" {
				t.Fatalf("%s %v: %+v", mode, steps, d.Changes)
			}
			for _, ch := range d.Changes {
				if (ch.Severity == domain.SeverityBreaking) != (mode != domain.CompatNone) || ch.OldValue != steps[0] || ch.NewValue != steps[1] {
					t.Errorf("%s %v: %+v", mode, steps, ch)
				}
			}
		}
	}
}

func TestEquivalentMultiples(t *testing.T) {
	for _, pair := range [][2]string{
		{"{type: number, multipleOf: 0.10}", "{type: number, multipleOf: 1e-1}"},
		{"{type: integer}", "{type: integer, multipleOf: 0.25}"},
		{"{type: integer, multipleOf: 1.5}", "{type: integer, multipleOf: 3}"},
		{"{type: integer, multipleOf: 15}", "{allOf: [{type: integer}, {multipleOf: 1.5}, {multipleOf: 2.5}]}"},
		{"{type: number, multipleOf: 0.6}", "{allOf: [{type: number, multipleOf: 0.2}, {multipleOf: 0.3}]}"},
		{"{type: string}", "{type: string, multipleOf: 2}"},
		{"{type: number, enum: [-1, 0, 1], minimum: 0, exclusiveMaximum: 1}", "{type: number, enum: [-1, 0, 1], minimum: 0, exclusiveMaximum: 1, multipleOf: 2}"},
		{"{type: number, enum: [0, 0.15]}", "{type: number, enum: [0, 0.15], multipleOf: 0.05}"},
		{"{type: number, minimum: 1.2, maximum: 1.2}", "{type: number, minimum: 1.2, maximum: 1.2, multipleOf: 0.3}"},
		{"{type: integer, exclusiveMinimum: -1, exclusiveMaximum: 1}", "{type: integer, exclusiveMinimum: -1, exclusiveMaximum: 1, multipleOf: 2}"},
	} {
		d := compareSchemas(t, composedDoc(pair[0], pair[0]), composedDoc(pair[1], pair[1]), domain.CompatFull)
		if len(d.Changes) != 0 {
			t.Errorf("%v: %+v", pair, d.Changes)
		}
	}
}

func TestMultipleOfWithinBounds(t *testing.T) {
	// Only -2 is lost. The first newly permitted negative multiple, -3,
	// lies outside the open interval.
	older := "{type: number, exclusiveMinimum: -3, maximum: 0, multipleOf: 2}"
	newer := "{type: number, exclusiveMinimum: -3, maximum: 0, multipleOf: 3}"
	d := compareSchemas(t, composedDoc(older, older), composedDoc(newer, newer), domain.CompatBackward)
	if d.BreakingCount != 1 || len(d.Changes) != 2 || d.Changes[0].Code != "REQUEST_CONSTRAINT_TIGHTENED" ||
		d.Changes[1].Code != "RESPONSE_CONSTRAINT_TIGHTENED" {
		t.Fatalf("incorrect overlap within bounds: %+v", d.Changes)
	}
}

func TestAlternativeMultipleOfGuarantees(t *testing.T) {
	for _, tc := range []struct{ schema, common string }{
		{"{anyOf: [{type: number, multipleOf: 0.25}, {type: number, multipleOf: 0.1}]}", "0.05"},
		{"{anyOf: [{type: number, multipleOf: 2}, {type: integer}]}", "1"},
		{"{anyOf: [{type: number, multipleOf: 2}, {type: number}]}", "unrestricted"},
	} {
		before := composedDoc("{}", "{type: number, multipleOf: 4}")
		d := compareSchemas(t, before, composedDoc("{}", tc.schema), domain.CompatBackward)
		if !slices.ContainsFunc(d.Changes, func(ch domain.DiffChange) bool {
			return ch.Code == "RESPONSE_CONSTRAINT_RELAXED" && ch.NewValue == tc.common && ch.Severity == domain.SeverityBreaking
		}) {
			t.Errorf("%s: %+v", tc.schema, d.Changes)
		}
	}
}

func TestMultipleOfAlternativeIdentity(t *testing.T) {
	const alternatives = `{oneOf: [{type: object, required: [kind], properties: {kind: {const: sale}, price: {type: number, multipleOf: 2}}}, {type: object, required: [kind], properties: {kind: {const: refund}, price: {type: number, multipleOf: 1}}}]}`
	next := strings.Replace(alternatives, "multipleOf: 2", "multipleOf: 4", 1)
	d := compareSchemas(t, composedDoc(alternatives, "{}"), composedDoc(next, "{}"), domain.CompatBackward)
	if d.BreakingCount != 1 || d.Changes[0].FieldPath != "price" || !strings.Contains(d.Changes[0].Path, `oneOf[kind="sale"]`) {
		t.Fatalf("missing change in tagged alternative: %+v", d.Changes)
	}
	// Without required tags the common step stays 1, but the branch change
	// must still appear in the structural signature.
	untag := func(s string) string { return composedDoc(strings.ReplaceAll(s, "required: [kind], ", ""), "{}") }
	d = compareSchemas(t, untag(alternatives), untag(next), domain.CompatBackward)
	if d.WarningCount != 1 || d.Changes[0].Code != "REQUEST_COMPOSITION_CHANGED" {
		t.Fatalf("missing alternative change: %+v", d.Changes)
	}
}

func TestRejectInvalidMultipleOf(t *testing.T) {
	for _, value := range []string{"0", "-0.0", "-0.5", ".inf", ".nan", "null", "true", "'1'", "[]"} {
		doc := composedDoc("{type: number, multipleOf: "+value+"}", "{}")
		if _, err := openapi.New().Parse(doc); err == nil || !strings.Contains(err.Error(), "multipleOf") {
			t.Errorf("expected multipleOf error for %s, got %v", value, err)
		}
	}
	// The LCM of these consecutive integers requires over 4096 bits.
	var arms []string
	for i := range 100 {
		arms = append(arms, fmt.Sprintf("{multipleOf: %d}", 9_000_000_000_000_000_000+int64(i)))
	}
	doc := composedDoc("{type: number, allOf: ["+strings.Join(arms, ",")+"]}", "{}")
	if _, err := openapi.New().Parse(doc); err == nil || !strings.Contains(err.Error(), "multipleOf") {
		t.Fatalf("unbounded multipleOf composition: %v", err)
	}
}
