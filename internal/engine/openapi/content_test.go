package openapi_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

const multipleRepresentations = `
openapi: 3.0.3
paths:
  /orders:
    post:
      requestBody:
        content:
          application/json: {schema: {type: object, properties: {id: {type: string}}}}
          application/xml: {schema: {type: object, properties: {currency: {type: string}}}}
      responses:
        200:
          content:
            application/json: {schema: {type: object, properties: {id: {type: string}}}}
            application/xml: {schema: {type: object, properties: {amount: {type: integer}}}}
            text/plain: {}
`

func TestAllMediaTypeSchemas(t *testing.T) {
	e := openapi.New()
	parsed, err := e.Parse(multipleRepresentations)
	if err != nil {
		t.Fatal(err)
	}
	op := parsed.Operations[0]
	if !slices.Equal(op.RequestFields, []string{"currency", "id"}) || !slices.Equal(op.ResponseFields, []string{"amount", "id"}) {
		t.Fatalf("fields from some media types missing: %+v", op)
	}
	updated := strings.Replace(multipleRepresentations, "properties: {currency:", "required: [currency], properties: {currency:", 1)
	updated = strings.Replace(updated, "amount: {type: integer}", "amount: {type: string}", 1)
	result, err := e.Diff(multipleRepresentations, updated, domain.CompatBackward)
	if err != nil {
		t.Fatal(err)
	}
	if result.BreakingCount != 2 || result.Changes[0].FieldPath != "currency" || result.Changes[1].FieldPath != "amount" {
		t.Fatalf("missed schema changes: %+v", result)
	}
	for _, change := range result.Changes {
		if !strings.Contains(change.Path, "[application/xml]") || change.Operation != "POST /orders" {
			t.Errorf("imprecise media type change: %+v", change)
		}
	}
}

func TestMediaSupportChanges(t *testing.T) {
	e := openapi.New()
	updated := strings.Replace(multipleRepresentations, "application/xml:", "application/yaml:", 1)
	updated = strings.Replace(updated, "text/plain:", "text/csv:", 1)
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull} {
		result, err := e.Diff(multipleRepresentations, updated, mode)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Changes) != 4 {
			t.Fatalf("%s: %+v", mode, result)
		}
		want := map[string]string{
			"REQUEST_MEDIA_TYPE_REMOVED": "application/xml", "REQUEST_MEDIA_TYPE_ADDED": "application/yaml",
			"RESPONSE_MEDIA_TYPE_REMOVED": "text/plain", "RESPONSE_MEDIA_TYPE_ADDED": "text/csv",
		}
		for _, ch := range result.Changes {
			media, ok := want[ch.Code]
			removed := strings.HasSuffix(ch.Code, "_REMOVED")
			breaks := mode == domain.CompatFull || removed == (mode == domain.CompatBackward)
			if !ok || ch.FieldPath != "" || ch.OldValue+ch.NewValue != media ||
				(ch.Severity == domain.SeverityBreaking) != breaks || (breaks && !strings.Contains(ch.Suggestion, media)) {
				t.Errorf("%s: unexpected media change %+v", mode, ch)
			}
			delete(want, ch.Code)
		}
	}
}

func TestMediaMatching(t *testing.T) {
	const doc = `openapi: 3.0.3
paths:
  /orders:
    post:
      requestBody:
        content:
          %s
`
	makeDoc := func(content string) string { return fmt.Sprintf(doc, content) }
	for _, tc := range []struct {
		old, next    string
		wantBreaking bool
	}{
		{`"Application/JSON; Charset=UTF-8": {}`, `"application/json;charset=utf-8": {}`, false},
		{`application/json: {}`, `"application/*": {}`, false},
		{`application/json: {}`, `"*/*": {}`, false},
		{`"application/*": {}`, `application/json: {}`, true},
		{`"application/*": {schema: {type: string}}`, `"application/*": {schema: {type: string}}
          application/json: {schema: {type: integer}}`, true},
	} {
		diff, err := openapi.New().Diff(makeDoc(tc.old), makeDoc(tc.next), domain.CompatBackward)
		if err != nil || diff.IsBreaking != tc.wantBreaking {
			t.Errorf("%s -> %s: %+v, %v", tc.old, tc.next, diff, err)
		}
	}
	for _, invalid := range []string{`"invalid": {}`, `application/json: {}
          Application/Json: {}`} {
		if _, err := openapi.New().Parse(makeDoc(invalid)); err == nil {
			t.Errorf("accepted malformed content: %s", invalid)
		}
	}
}

func TestSharedSchemaVisibilityAndHeaderCase(t *testing.T) {
	const doc = `openapi: 3.0.3
paths:
  /users:
    post:
      parameters:
        - {name: X-Token, in: header, required: true, schema: {type: string}}
      requestBody:
        content:
          application/json: {schema: {$ref: "#/components/schemas/User"}}
      responses:
        200:
          content:
            application/json: {schema: {$ref: "#/components/schemas/User"}}
components:
  schemas:
    ID: {type: string, readOnly: true}
    User:
      type: object
      required: [id, password]
      properties:
        id: {$ref: "#/components/schemas/ID"}
        password: {type: string, writeOnly: true}
        name: {type: string}
`
	e := openapi.New()
	parsed, err := e.Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	op := parsed.Operations[0]
	if !slices.Equal(op.RequestFields, []string{"header.X-Token", "name", "password"}) || !slices.Equal(op.ResponseFields, []string{"id", "name"}) {
		t.Fatalf("readOnly/writeOnly exposure incorrect: %+v", op)
	}
	old := strings.Replace(doc, "X-Token", "x-token", 1)
	old = strings.Replace(old, "required: [id, password]", "required: [password]", 1)
	diff, err := e.Diff(old, doc, domain.CompatBackward)
	if err != nil || diff.IsBreaking {
		t.Fatalf("requiring read-only id must not change requests: %+v, %v", diff, err)
	}
}

func TestRequirednessBothDeploymentOrders(t *testing.T) {
	const older = `openapi: 3.0.3
paths:
  /orders:
    post:
      parameters:
        - {in: query, name: version, required: true, schema: {type: integer}}
      requestBody:
        required: true
        content:
          application/json: {schema: {type: object, required: [id], properties: {id: {type: integer}}}}
      responses:
        200:
          content:
            application/json: {schema: {type: object, properties: {total: {type: integer}}}}
`
	newer := strings.NewReplacer("required: true", "required: false", "required: [id], ", "", "properties: {total:", "required: [total], properties: {total:").Replace(older)
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull} {
		check := func(old, next string, breaking bool, want ...string) {
			t.Helper()
			diff, err := openapi.New().Diff(old, next, mode)
			if err != nil || len(diff.Changes) != len(want) {
				t.Fatalf("%s: %+v, %v", mode, diff, err)
			}
			for i, change := range diff.Changes {
				if change.Code != want[i] || (change.Severity == domain.SeverityBreaking) != breaking || (change.Suggestion != "") != breaking {
					t.Errorf("%s: %+v", mode, change)
				}
			}
		}
		check(older, newer, mode != domain.CompatBackward, "REQUEST_PARAM_MADE_OPTIONAL", "REQUEST_BODY_MADE_OPTIONAL", "REQUEST_FIELD_MADE_OPTIONAL", "RESPONSE_FIELD_MADE_REQUIRED")
		check(newer, older, mode != domain.CompatForward, "REQUEST_PARAM_MADE_REQUIRED", "REQUEST_BODY_MADE_REQUIRED", "REQUEST_FIELD_MADE_REQUIRED", "RESPONSE_FIELD_MADE_OPTIONAL")
	}
}

func TestStatusOverrideComparesThePreviouslySelectedPayload(t *testing.T) {
	const header = "openapi: 3.1.0\npaths:\n  /items:\n    get:\n      responses:\n"
	response := func(status, typ string) string {
		return fmt.Sprintf("        '%s': {description: ok, content: {application/json: {schema: {type: object, required: [id], properties: {id: {type: %s}}}}}}\n", status, typ)
	}
	fallback := response("default", "string")
	success := response("2XX", "integer")
	for _, tc := range []struct {
		name, old, code, typ string
		breaking             bool
	}{
		{"default to specific", fallback, "200", "integer", true},
		{"default to range", fallback, "2XX", "integer", true},
		{"range to specific", success, "200", "string", true},
		{"range wins", fallback + success, "200", "integer", false},
		{"default cannot mask range", fallback + success, "201", "string", true},
		{"unrelated range", success, "404", "string", false},
		{"identical", success, "202", "integer", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := header + tc.old
			diff, err := openapi.New().Diff(old, old+response(tc.code, tc.typ), domain.CompatBackward)
			if err != nil {
				t.Fatal(err)
			}
			if diff.IsBreaking != tc.breaking {
				t.Fatal(diff.Changes)
			}
			if tc.breaking && !slices.ContainsFunc(diff.Changes, func(c domain.DiffChange) bool {
				return c.Severity == domain.SeverityBreaking && c.Operation == "GET /items" && c.FieldPath == "id" && strings.Contains(c.Path, ".response."+tc.code+".")
			}) {
				t.Fatalf("unscoped change: %+v", diff.Changes)
			}
		})
	}
}
