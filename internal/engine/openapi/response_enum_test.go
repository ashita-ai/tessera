package openapi

import (
	"strings"
	"testing"
)

func TestResponseEnumAt(t *testing.T) {
	const src = `openapi: 3.1.0
paths:
  /items:
    get:
      responses:
        "200":
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Page'}
components:
  schemas:
    Page:
      type: object
      properties:
        items:
          type: array
          items: {$ref: '#/components/schemas/Item'}
    Item:
      type: object
      properties:
        code: {$ref: '#/components/schemas/Code', description: "A state"}
    Code: {type: string, enum: [open, closed]}
`
	check := func(raw, op, status, field string, want bool) {
		t.Helper()
		var root map[string]any
		if err := UnmarshalDocument(raw, &root); err != nil {
			t.Fatal(err)
		}
		got, ok := ResponseEnumAt(root, op, status, field)
		if ok != want || ok && (got.Model != "Page" || got.Field != field || len(got.Values) != 2 || !got.Values["open"] || !got.Values["closed"]) {
			t.Fatal(ok, got, raw)
		}
	}
	const op, field = "GET /items", "items[].code"
	check(src, op, "200", field, true)
	check(src, "POST /items", "200", field, false)
	check(src, op, "404", field, false)
	check(src, op, "200", "items.code", false)
	for _, pair := range [][2]string{
		{"description:", "const:"},
		{"application/json", "text/plain"},
		{"Page'}", "Page', additionalProperties: false}"},
		{"code: {", "'odd.key': {type: integer}\n        code: {"},
		{"[open, closed]", "[open, 1]"},
		{"[open, closed]", "[open, open]"},
		{"#/components/schemas/Code", "other.yaml#/components/schemas/Code"},
	} {
		check(strings.Replace(src, pair[0], pair[1], 1), op, "200", field, false)
	}
}
