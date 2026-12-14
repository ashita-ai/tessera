package openapi_test

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestNestedSchemaValues(t *testing.T) {
	for _, tc := range []struct{ schema, context string }{
		{"{type: object, properties: {price: false}}", "price"},
		{"{type: array, items: false}", "items"},
		{"{type: object, properties: {price: 99}}", "price"},
		{"{type: array, items: [string]}", "items"},
		{"{type: object, properties: {price: null}}", "price"},
		{"{allOf: [{type: number}, false]}", "allOf[1]"},
	} {
		for _, doc := range []string{composedDoc(tc.schema, "{}"), composedDoc("{}", tc.schema)} {
			_, err := openapi.New().Parse(doc)
			if err == nil || !strings.Contains(err.Error(), tc.context) {
				t.Errorf("expected schema error at %s for %s, got %v", tc.context, tc.schema, err)
			}
		}
	}
}

func TestNestedTrueSchemaMatchesEmptySchema(t *testing.T) {
	for _, schema := range []string{
		"{type: object, properties: {price: true}}",
		"{type: array, items: true}",
		"{allOf: [{type: integer}, true]}",
	} {
		doc := composedDoc(schema, schema)
		empty := strings.ReplaceAll(doc, "true", "{}")
		d := compareSchemas(t, doc, empty, domain.CompatFull)
		if len(d.Changes) != 0 {
			t.Errorf("%s: %+v", schema, d)
		}
		if _, err := openapi.New().Parse(strings.ReplaceAll(doc, "3.1.0", "3.0.3")); err == nil {
			t.Errorf("accepted boolean schema in OpenAPI 3.0: %s", schema)
		}
	}
}

func TestReferencedBooleanSchema(t *testing.T) {
	body := "{type: object, properties: {price: {$ref: '#/components/schemas/Price'}}}"
	before := composedDoc(body, body) + "components: {schemas: {Price: true}}\n"
	after := strings.Replace(before, "Price: true", "Price: {type: number}", 1)
	d := compareSchemas(t, before, after, domain.CompatBackward)
	if d.BreakingCount != 1 || d.Changes[0].FieldPath != "price" || d.Changes[0].Code != "REQUEST_TYPE_CHANGED" {
		t.Fatal(d)
	}
	if _, err := openapi.New().Parse(strings.Replace(before, "Price: true", "Price: false", 1)); err == nil || !strings.Contains(err.Error(), "false schema") {
		t.Fatal(err)
	}
}
