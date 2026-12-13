package openapi_test

import (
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
