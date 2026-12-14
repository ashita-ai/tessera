package openapi_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

const swaggerDoc = `swagger: "2.0"
consumes: [application/json]
produces: [application/json, application/xml]
definitions:
  Item:
    type: object
    properties:
      id: {type: string}
      price: {type: number}
parameters:
  ItemBody: {in: body, name: item, schema: {$ref: '#/definitions/Item'}}
responses:
  ItemReply: {description: OK, schema: {$ref: '#/definitions/Item'}}
paths:
  /items:
    parameters: [{$ref: '#/parameters/ItemBody'}]
    post:
      parameters: [{in: query, name: size, type: integer, maximum: 20}]
      responses:
        200: {$ref: '#/responses/ItemReply'}
        204: {description: empty}
  /preview:
    get:
      produces: [text/plain]
      responses:
        200: {description: OK, schema: {type: string}}
`

func TestSwagger20Payloads(t *testing.T) {
	e := openapi.New()
	parsed, err := e.Parse(swaggerDoc)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Operations) != 2 {
		t.Fatal(parsed.Operations)
	}
	op := parsed.Operations[1]
	if op.Key != "POST /items" || !slices.Equal(op.RequestFields, []string{"id", "price", "query.size"}) || !slices.Equal(op.ResponseFields, []string{"id", "price"}) {
		t.Fatal(op)
	}
	for _, tc := range []struct{ name, old, next, field, dir string }{
		{"field removal", "price: {type: number}", "", "price", "response"},
		{"body required", "name: item", "name: item, required: true", "", "request"},
		{"constraint", "maximum: 20", "maximum: 10", "query.size", "request"},
		{"request type", "consumes: [application/json]", "consumes: [application/xml]", "", "request"},
		{"remove XML", "application/json, application/xml", "application/json", "", "response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diff, err := e.Diff(swaggerDoc, strings.Replace(swaggerDoc, tc.old, tc.next, 1), domain.CompatBackward)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, c := range diff.Changes {
				if c.Operation == "GET /preview" {
					t.Fatalf("operation-specific produces was ignored: %+v", c)
				}
				if c.Operation == op.Key && c.FieldPath == tc.field && c.Direction == tc.dir && c.Severity == domain.SeverityBreaking {
					found = true
				}
			}
			if !found {
				t.Fatalf("missed break: %+v", diff.Changes)
			}
		})
	}
	// The body name is descriptive and never appears on the wire.
	renamed, err := e.Diff(swaggerDoc, strings.Replace(swaggerDoc, "name: item", "name: document", 1), domain.CompatBackward)
	if err != nil || renamed.IsBreaking {
		t.Fatalf("body rename: %+v %v", renamed, err)
	}
}

func TestSwaggerFormAndFallbacks(t *testing.T) {
	const form = `swagger: 2.0
paths:
  /upload:
    post:
      consumes: [multipart/form-data]
      parameters: [{name: file, in: formData, type: file}]
      responses:
        '200': {description: OK, schema: {type: object, properties: {id: {type: string}}}}
`
	e := openapi.New()
	parsed, err := e.Parse(form)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(parsed.Operations[0].ResponseFields, []string{"id"}) || !slices.Equal(parsed.Operations[0].RequestFields, []string{"formData.file"}) {
		t.Fatal(parsed)
	}
	for _, next := range []string{
		strings.Replace(form, "file}]", "file}, {in: body, name: data, schema: {type: string}}]", 1),
		strings.Replace(form, "multipart/form-data", "invalid", 1),
		strings.Replace(form, "multipart/form-data", "multipart/form-data, MULTIPART/form-data", 1),
		strings.Replace(form, "formData, type: file", "body", 1),
		strings.Replace(swaggerDoc, "#/definitions/Item", "#/definitions/Missing", 1),
		strings.Replace(swaggerDoc, "application/json, application/xml", "false", 1),
		strings.Replace(swaggerDoc, "\"2.0\"", "\"1.2\"", 1),
	} {
		if _, err := e.Parse(next); err == nil {
			t.Fatalf("accepted invalid document: %s", next)
		}
	}
}
