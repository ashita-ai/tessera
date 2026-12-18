package openapi

import (
	"maps"
	"strings"
	"testing"
)

func TestRequestKeys(t *testing.T) {
	const raw = `openapi: 3.1.0
paths:
  /orders:
    post:
      requestBody: {$ref: '#/components/requestBodies/NewOrder'}
      responses:
        '201':
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Order'}
components:
  requestBodies:
    NewOrder:
      required: true
      content:
        'application/vnd.order+json; charset=utf-8':
          schema: {$ref: '#/components/schemas/Order'}
  schemas:
    Order:
      type: object
      required: [id, token]
      properties:
        id: {type: string, readOnly: true}
        token: {type: string, writeOnly: true}
        note: {type: string}
`
	for _, required := range []bool{false, true} {
		doc := raw
		if !required {
			doc = strings.Replace(doc, "required: true", "", 1)
		}
		got, err := OperationKeys(doc)
		if err != nil {
			t.Fatal(err)
		}
		op := got["POST /orders"]
		r := op.Request
		if r == nil || r.BodyRequired != required || !maps.Equal(r.Fields, map[string]bool{"token": true, "note": true}) || !maps.Equal(r.Required, map[string]bool{"token": true}) || !maps.Equal(op.Response.Fields, map[string]bool{"id": true, "note": true}) {
			t.Fatalf("request %+v response %+v", r, op.Response)
		}
	}
	for _, pair := range [][2]string{
		{"required: true", "required: 1"},
		{"      type: object", "      type: object\n      readOnly: true"},
		{"      type: object", "      type: object\n      allOf: [{type: object}]"},
		{"application/vnd.order+json", "application/xml"},
		{"      content:\n        'application/vnd", "      content:\n        application/json: {schema: {type: object}}\n        'application/vnd"},
		{"openapi: 3.1.0", "openapi: 3.1.0\njsonSchemaDialect: 'https://example.test/other'"},
		{"readOnly: true", "readOnly: 'yes'"},
	} {
		got, err := OperationKeys(strings.Replace(raw, pair[0], pair[1], 1))
		if err == nil && got["POST /orders"].Request != nil {
			t.Errorf("%s should be unknown", pair[1])
		}
	}
}
