package openapi_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

const baseOpenAPI = `
openapi: 3.0.3
info:
  title: Orders API
  version: "1.0.0"
paths:
  /orders/{id}:
    get:
      summary: Get an order
      parameters:
        - name: id
          in: path
          required: true
          schema:
            type: string
        - name: include_items
          in: query
          required: false
          schema:
            type: boolean
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Order"
  /orders:
    post:
      summary: Create an order
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [customer_id, amount]
              properties:
                customer_id:
                  type: string
                amount:
                  type: integer
                currency:
                  type: string
                  enum: [USD, EUR]
      responses:
        "201":
          description: Created
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Order"
components:
  schemas:
    Order:
      type: object
      required: [id, total, status]
      properties:
        id:
          type: string
        total:
          type: number
        status:
          type: string
          enum: [pending, paid]
`

func TestOpenAPIParseAndCompatibleEvolution(t *testing.T) {
	eng := openapi.New()
	parsed, err := eng.Parse(baseOpenAPI)
	if err != nil {
		t.Fatalf("parse base: %v", err)
	}
	if len(parsed.Operations) != 2 {
		t.Fatalf("expected 2 operations, got %d", len(parsed.Operations))
	}

	// Compatible change:
	// - Widen request input type integer -> number (contravariant SAFE!)
	// - Add optional query param (SAFE!)
	// - Add optional response field (covariant SAFE!)
	// - Narrow response output type number -> integer (covariant SAFE!)
	compatibleSpec := `
openapi: 3.0.3
info:
  title: Orders API
  version: "1.1.0"
paths:
  /orders/{id}:
    get:
      parameters:
        - name: id
          in: path
          required: true
          schema:
            type: string
        - name: include_items
          in: query
          required: false
          schema:
            type: boolean
        - name: locale
          in: query
          required: false
          schema:
            type: string
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Order"
  /orders:
    post:
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [customer_id, amount]
              properties:
                customer_id:
                  type: string
                amount:
                  type: number
                currency:
                  type: string
                  enum: [USD, EUR, GBP]
                notes:
                  type: string
      responses:
        "201":
          description: Created
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Order"
components:
  schemas:
    Order:
      type: object
      required: [id, total, status]
      properties:
        id:
          type: string
        total:
          type: integer
        status:
          type: string
          enum: [pending, paid]
        tracking_url:
          type: string
`
	diff, err := eng.Diff(baseOpenAPI, compatibleSpec, domain.CompatBackward)
	if err != nil {
		t.Fatalf("diff compatible: %v", err)
	}
	if diff.IsBreaking {
		t.Fatalf("expected compatible diff, got breaking changes: %+v", diff.Changes)
	}
}

func TestOpenAPIDirectionalBreakingChanges(t *testing.T) {
	eng := openapi.New()

	// Breaking changes:
	// 1. Add required query param on GET /orders/{id}
	// 2. Add required request field on POST /orders
	// 3. Remove response field `status` from Order
	// 4. Remove enum value EUR from request currency
	// 5. Add auth requirement where none existed
	breakingSpec := `
openapi: 3.0.3
info:
  title: Orders API
  version: "2.0.0"
paths:
  /orders/{id}:
    get:
      security:
        - bearerAuth: []
      parameters:
        - name: id
          in: path
          required: true
          schema:
            type: string
        - name: tenant_id
          in: query
          required: true
          schema:
            type: string
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Order"
  /orders:
    post:
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [customer_id, amount, idempotency_key]
              properties:
                customer_id:
                  type: string
                amount:
                  type: integer
                idempotency_key:
                  type: string
                currency:
                  type: string
                  enum: [USD]
      responses:
        "201":
          description: Created
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Order"
components:
  schemas:
    Order:
      type: object
      required: [id, total]
      properties:
        id:
          type: string
        total:
          type: number
`
	diff, err := eng.Diff(baseOpenAPI, breakingSpec, domain.CompatBackward)
	if err != nil {
		t.Fatalf("diff breaking: %v", err)
	}
	if !diff.IsBreaking {
		t.Fatalf("expected breaking diff")
	}
	codes := map[string]bool{}
	for _, c := range diff.Changes {
		if c.Severity == domain.SeverityBreaking {
			codes[c.Code] = true
		}
	}
	for _, want := range []string{
		"AUTH_REQUIREMENT_ADDED",
		"REQUEST_PARAM_ADDED_REQUIRED",
		"REQUEST_FIELD_ADDED_REQUIRED",
		"REQUEST_ENUM_VALUE_REMOVED",
		"RESPONSE_FIELD_REMOVED",
	} {
		if !codes[want] {
			t.Errorf("expected breaking code %s, got %+v", want, diff.Changes)
		}
	}
}

func TestYAMLStatusKeys(t *testing.T) {
	const doc = `openapi: 3.0.3
paths:
  /orders:
    get:
      responses:
        200:
          description: OK
          content:
            application/json:
              schema:
                type: object
                properties:
                  currency: {type: string}
        default:
          description: Fallback`
	eng := openapi.New()
	parsed, err := eng.Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Operations) != 1 || !slices.Equal(parsed.Operations[0].StatusCodes, []string{"200", "default"}) || !slices.Equal(parsed.Operations[0].ResponseFields, []string{"currency"}) {
		t.Fatalf("lost schema under numeric response: %+v", parsed.Operations)
	}
	newSpec := strings.Replace(doc, "currency:", "unit:", 1)
	diff, err := eng.Diff(doc, newSpec, domain.CompatBackward)
	if err != nil || diff.BreakingCount != 1 || diff.Changes[0].FieldPath != "currency" {
		t.Fatalf("field removal missed: %+v %v", diff, err)
	}
}

func TestDirectionalConstraints(t *testing.T) {
	const template = `openapi: 3.0.3
paths:
  /orders:
    post:
      requestBody:
        content:
          application/json:
            schema: {%s}
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema: {%s}
`
	for _, tc := range []struct {
		name, oldReq, newReq, oldRes, newRes, code string
	}{
		{"max added", "type: string", "type: string, maxLength: 20", "", "", "REQUEST_CONSTRAINT_TIGHTENED"},
		{"min added", "type: integer", "type: integer, minimum: 0", "", "", "REQUEST_CONSTRAINT_TIGHTENED"},
		{"enum added", "type: string", "type: string, enum: [USD, EUR]", "", "", "REQUEST_ENUM_ADDED"},
		{"enum removed", "", "", "type: string, enum: [EUR, USD]", "type: string", "RESPONSE_ENUM_REMOVED"},
		{"limit removed", "", "", "type: string, maxLength: 8", "type: string", "RESPONSE_CONSTRAINT_RELAXED"},
		{"limit relaxed", "", "", "type: integer, minimum: 0", "type: integer, minimum: -1", "RESPONSE_CONSTRAINT_RELAXED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldSpec := fmt.Sprintf(template, tc.oldReq, tc.oldRes)
			newSpec := fmt.Sprintf(template, tc.newReq, tc.newRes)
			for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
				eng := openapi.New()
				diff, err := eng.Diff(oldSpec, newSpec, mode)
				if err != nil || len(diff.Changes) != 1 || diff.Changes[0].Code != tc.code || diff.IsBreaking != (mode == domain.CompatBackward || mode == domain.CompatFull) {
					t.Fatalf("mode %s: %+v %v", mode, diff, err)
				}
				reverse, err := eng.Diff(newSpec, oldSpec, mode)
				if err != nil || reverse.IsBreaking != (mode == domain.CompatForward || mode == domain.CompatFull) {
					t.Fatalf("reverse mode %s: %+v %v", mode, reverse, err)
				}
			}
		})
	}
}

func TestOptionalAuthentication(t *testing.T) {
	const doc = `openapi: 3.0.3
security: [{}, {bearerAuth: []}]
paths:
  /orders:
    get:
      responses: {}
    post:
      security: []
      responses: {}`
	diff, err := openapi.New().Diff(doc, strings.Replace(doc, "{}, ", "", 1), domain.CompatBackward)
	if err != nil || diff.BreakingCount != 1 || diff.Changes[0].Operation != "GET /orders" || diff.Changes[0].Code != "AUTH_REQUIREMENT_ADDED" {
		t.Fatalf("missed removal of anonymous access: %+v %v", diff, err)
	}
}

func TestReferenceResolution(t *testing.T) {
	const doc = `openapi: 3.1.0
paths:
  /tree:
    $ref: "#/components/pathItems/Tree"
components:
  pathItems:
    Tree:
      get:
        responses:
          200:
            description: OK
            content:
              application/json:
                schema:
                  type: object
                  properties:
                    left: {$ref: "#/components/schemas/Node"}
                    right: {$ref: "#/components/schemas/Node"}
  schemas:
    Node:
      type: object
      example: {$ref: "literal"}
      properties:
        label: {type: string}
        child: {$ref: "#/components/schemas/Node"}`
	eng := openapi.New()
	parsed, err := eng.Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"left", "left.child", "left.label", "right", "right.child", "right.label"}
	if len(parsed.Operations) != 1 || !slices.Equal(parsed.Operations[0].ResponseFields, want) {
		t.Fatalf("incorrect recursive fields: %+v", parsed.Operations)
	}
	for _, ref := range []string{"#/components/schemas/Missing", "other.yaml#/Node"} {
		invalid := strings.Replace(doc, "#/components/schemas/Node", ref, 1)
		if _, err := eng.Diff(doc, invalid, domain.CompatBackward); err == nil || !strings.Contains(err.Error(), ref) {
			t.Fatalf("unresolved reference %q: %v", ref, err)
		}
	}
	if _, err := eng.Parse(strings.Replace(doc, "    Tree:", "    Tree: {$ref: \"#/components/pathItems/Tree\"}\n    Other:", 1)); err == nil || !strings.Contains(err.Error(), "cyclic") {
		t.Fatalf("bare alias cycle: %v", err)
	}
}

func TestOpenAPIExpansionLimit(t *testing.T) {
	const prefix = `openapi: 3.1.0
paths:
  /test:
    get:
      responses:
        200:
          content:
            application/json:
              schema: `
	spec := prefix + strings.Repeat("{type: array, items: ", 130) + "{type: string}" + strings.Repeat("}", 130)
	if _, err := openapi.New().Parse(spec); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("deep expansion: %v", err)
	}
}

func TestTypeChangeDoesNotMaskTighterConstraints(t *testing.T) {
	const doc = `openapi: 3.0.3
paths:
  /orders:
    get:
      parameters:
        - {name: limit, in: query, schema: {type: integer}}
      responses: {}`
	eng := openapi.New()
	diff, err := eng.Diff(doc, strings.Replace(doc, "integer", "number, maximum: 10", 1), domain.CompatBackward)
	if err != nil || diff.BreakingCount != 1 || len(diff.Changes) != 2 || diff.Changes[1].Code != "REQUEST_CONSTRAINT_TIGHTENED" {
		t.Fatalf("missed constraint: %+v %v", diff, err)
	}
	diff, err = eng.Diff(doc, strings.Replace(doc, "integer", "string", 1), domain.CompatForward)
	if err != nil || !diff.IsBreaking {
		t.Fatalf("unrelated types must also break forward mode: %+v %v", diff, err)
	}
}

func TestDialectSelection(t *testing.T) {
	api := openapi.New()
	for _, header := range []string{"openapi: 3.0.4", "openapi: 3.1.0", "openapi: 3.1.12", "openapi: 3.2.0", "swagger: '2.0'", "swagger: 2.0"} {
		if _, err := api.Parse(header + "\npaths: {}"); err != nil {
			t.Errorf("%s: %v", header, err)
		}
	}
	for _, header := range []string{"openapi: null", "openapi: 41001", "openapi: 3.0", "openapi: 3.1.x", "openapi: '3.1.0 junk'", "openapi: 3.3.0", "openapi: 4.0.0", "openapi: 3.1.0\nswagger: '2.0'"} {
		raw := header + "\npaths: {}"
		if _, err := api.Parse(raw); err == nil {
			t.Errorf("parsed %s", header)
		}
		if _, err := api.Diff(baseOpenAPI, raw, domain.CompatBackward); err == nil {
			t.Errorf("compared %s", header)
		}
	}
}
