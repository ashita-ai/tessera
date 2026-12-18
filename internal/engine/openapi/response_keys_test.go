package openapi

import (
	"maps"
	"strings"
	"testing"
)

func responseOnly(raw string) (map[string]ResponseKeySet, error) {
	ops, err := OperationKeys(raw)
	if err != nil {
		return nil, err
	}
	result := make(map[string]ResponseKeySet, len(ops))
	for k, v := range ops {
		result[k] = v.Response
	}
	return result, nil
}

func TestResponseKeys(t *testing.T) {
	const raw = `openapi: 3.1.0
paths:
  /orders/{id}:
    get:
      responses:
        200: {$ref: '#/components/responses/Order'}
        '404':
          content:
            application/json:
              schema: {type: object, properties: {error: {type: string}}}
    post:
      responses:
        '200': {$ref: '#/components/responses/Order'}
        '201':
          content:
            'application/json; charset=utf-8':
              schema: {type: object, properties: {created: {type: boolean}}, additionalProperties: true}
            application/vnd.example+json:
              schema: {type: object, properties: {reference: {type: string}}, additionalProperties: false}
        '204': {description: Empty}
    patch:
      responses:
        2XX:
          content:
            application/json: {schema: {type: object, additionalProperties: {type: string}}}
        default: {description: Error}
    delete:
      responses:
        204: {description: Empty}
components:
  responses:
    Order:
      content:
        application/json:
          schema: {$ref: '#/components/schemas/Alias'}
  schemas:
    Alias: {$ref: '#/components/schemas/Order'}
    Order:
      type: object
      additionalProperties: false
      required: [id]
      properties:
        id: {type: string, readOnly: true}
        key: {type: string, writeOnly: true}
        optional: {anyOf: [{type: integer}, {type: 'null'}]}
        address: {type: object, properties: {street: {type: string}}}
        'literal.name': {type: string}
`
	got, err := responseOnly(raw)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := New().Parse(raw)
	if err != nil || len(got) != len(parsed.Operations) {
		t.Fatalf("operation mismatch %v: %+v", err, got)
	}
	for _, op := range parsed.Operations {
		if _, ok := got[op.Key]; !ok {
			t.Fatalf("missing %q", op.Key)
		}
	}
	names := map[string]bool{"id": true, "optional": true, "address": true, "literal.name": true}
	if get := got["GET /orders/{id}"]; get.Open || !maps.Equal(get.Fields, names) {
		t.Fatalf("unexpected response fields %+v", get)
	}
	names["created"], names["reference"] = true, true
	if post := got["POST /orders/{id}"]; !post.Open || !maps.Equal(post.Fields, names) {
		t.Fatalf("incomplete union %+v", post)
	}
	if patch := got["PATCH /orders/{id}"]; !patch.Open || patch.Fields == nil || len(patch.Fields) != 0 {
		t.Fatalf("expected a known map with no named properties: %+v", patch)
	}
	if del := got["DELETE /orders/{id}"]; del.Fields != nil {
		t.Fatalf("bodyless response treated as an empty object: %+v", del)
	}
}

func TestResponseKeysOpenByDefault(t *testing.T) {
	const raw = `{"openapi":"3.1.0","paths":{"/item":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}}}}}}},"components":{"schemas":{"Item":{"type":"object","properties":{"id":{"type":"string"}}}}}}`
	for _, tc := range []struct {
		extra string
		open  bool
	}{{"", true}, {`"additionalProperties":true,`, true}, {`"additionalProperties":false,`, false}} {
		doc := strings.Replace(raw, `"properties":`, tc.extra+`"properties":`, 1)
		got, err := responseOnly(doc)
		set := got["GET /item"]
		if err != nil || set.Open != tc.open || !maps.Equal(set.Fields, map[string]bool{"id": true}) {
			t.Fatalf("%s: %+v %v", tc.extra, got, err)
		}
	}
}

func TestResponseKeysSwagger(t *testing.T) {
	const raw = `swagger: "2.0"
produces: [application/json]
paths:
  /item:
    get:
      responses:
        200: {schema: {$ref: '#/definitions/Item'}}
    post:
      produces: [text/plain]
      responses:
        200: {schema: {$ref: '#/definitions/Item'}}
definitions:
  Item: {type: object, properties: {id: {type: string}}, additionalProperties: false}
`
	got, err := responseOnly(raw)
	if err != nil || len(got) != 2 || !got["GET /item"].Fields["id"] || got["GET /item"].Open || got["POST /item"].Fields != nil {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestResponseKeysUnknown(t *testing.T) {
	const raw = `openapi: 3.1.0
paths:
  /item:
    get:
      responses:
        200:
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Item'}
components:
  schemas:
    Item: {type: object, properties: {id: {type: string}}}
`
	for _, tc := range []struct{ name, before, after string }{
		{"head", "get:", "head:"},
		{"missing schema", "schema:", "example:"},
		{"only default", "200:", "default:"},
		{"only error", "200:", "400:"},
		{"missing success", "200:", "201: {description: no schema}\n        200:"},
		{"bad status", "200:", "2x0: {}\n        200:"},
		{"space before status", "200:", "' 201': {}\n        200:"},
		{"colliding YAML statuses", "200:", "0xc8: {}\n        '200':"},
		{"contradictory extra values", "type: object", "type: object, additionalProperties: {not: {}}"},
		{"fallback", "200:", "default: {}\n        200:"},
		{"mixed status", "200:", "201: {content: {application/json: {schema: {type: array}}}}\n        200:"},
		{"mixed media", "application/json:", "text/plain: {}\n            application/json:"},
		{"alternate JSON", "application/json:", "application/vnd.test+json: {schema: {type: string}}\n            application/json:"},
		{"wildcard", "application/json:", "'application/*':"},
		{"wildcard vendor", "application/json:", "'application/*+json':"},
		{"media ref", "schema: {", "$ref: '#/other'\n              schema: {"},
		{"ref sibling", "schema: {", "schema: {type: object, "},
		{"different ref kind", "schemas", "other"},
		{"custom dialect", "paths:", "jsonSchemaDialect: 'https://example.test/schema'\npaths:"},
		{"nullable", "type: object", "type: object, nullable: true"},
		{"inferred object", "type: object, ", ""},
		{"bad properties", "properties:", "properties: malformed, other:"},
		{"bad visibility", "type: string", "type: string, writeOnly: invalid"},
		{"unknown required property", "type: object", "type: object, required: [other]"},
		{"array", "type: object", "type: array"},
		{"allOf", "type: object", "type: object, allOf: [{type: object}]"},
		{"anyOf", "type: object", "type: object, anyOf: [{type: object}]"},
		{"oneOf", "type: object", "type: object, oneOf: [{type: object}]"},
		{"patterns", "type: object", "type: object, patternProperties: {'^x': {type: string}}"},
		{"conditional", "type: object", "type: object, if: {}, then: {additionalProperties: false}"},
		{"unknown ref", "type: object", "type: object, $dynamicRef: '#item'"},
		{"unsupported property policy", "type: object", "type: object, unevaluatedProperties: false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := strings.ReplaceAll(raw, tc.before, tc.after)
			got, err := responseOnly(doc)
			if err != nil || len(got) != 1 {
				t.Fatalf("lost operation: %+v %v", got, err)
			}
			for key, set := range got {
				if set.Fields != nil || set.Open {
					t.Fatalf("unsupported projection %s: %+v", key, set)
				}
			}
		})
	}
}

func TestResponseKeysStrict(t *testing.T) {
	for _, raw := range []string{
		"paths: {}",
		"openapi: 3.1.0\npaths: {}\npaths: {}",
		"openapi: 3.1.0\n---\npaths: {}",
		`openapi: 3.0.3
paths:
  /x:
    get:
      responses:
        200: {content: {application/json: {schema: {$ref: 'other.yaml#/Item'}}}}
`,
		`openapi: 3.1.0
paths:
  /x:
    get:
      responses:
        200: {content: {application/json: {schema: {type: object, additionalProperties: invalid}}}}
`,
	} {
		if got, err := responseOnly(raw); err == nil || got != nil {
			t.Fatalf("accepted invalid spec: %+v", got)
		}
	}
}
