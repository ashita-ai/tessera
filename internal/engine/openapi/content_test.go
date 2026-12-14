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

func TestValidationAddedToExistingMedia(t *testing.T) {
	doc := func(media string) string {
		return strings.ReplaceAll(composedDoc("{}", "{}"), "schema: {}", media)
	}
	for _, empty := range []string{"{}", "{schema: true}", "{schema: {}}", "{schema: {description: contents}}"} {
		before := doc(empty)
		for _, pair := range [][2]string{{before, doc("{}")}, {doc("{}"), before}} {
			if d := compareSchemas(t, pair[0], pair[1], domain.CompatFull); len(d.Changes) != 0 {
				t.Fatalf("equivalent unrestricted media %s: %+v", empty, d.Changes)
			}
		}
		for _, tc := range []struct{ rule, code string }{
			{"{pattern: '^abc'}", "PATTERN_ADDED"},
			{"{type: array, items: {type: string}, uniqueItems: true}", "UNIQUE_ITEMS_ADDED"},
		} {
			after := doc("{schema: " + tc.rule + "}")
			for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
				d := compareSchemas(t, before, after, mode)
				for _, dir := range []string{"request", "response"} {
					code := strings.ToUpper(dir) + "_" + tc.code
					breaks := mode == domain.CompatFull || (dir == "request" && mode == domain.CompatBackward) || (dir == "response" && mode == domain.CompatForward)
					if !slices.ContainsFunc(d.Changes, func(ch domain.DiffChange) bool {
						return ch.Code == code && ch.Direction == dir && ch.Operation == "POST /records" &&
							(ch.Severity == domain.SeverityBreaking) == breaks
					}) {
						t.Fatalf("%s %s expected %s breaking=%v: %+v", mode, empty, code, breaks, d.Changes)
					}
				}
			}
		}
	}
}

func TestRemovingValidationPreservesMediaSupport(t *testing.T) {
	before := composedDoc("{type: string}", "{type: string}")
	after := strings.ReplaceAll(before, "schema: {type: string}", "{}")
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
		d := compareSchemas(t, before, after, mode)
		if len(d.Changes) != 2 || d.Changes[0].Code != "REQUEST_SCHEMA_REMOVED" || d.Changes[1].Code != "RESPONSE_SCHEMA_REMOVED" ||
			(d.Changes[0].Severity == domain.SeverityBreaking) != (mode == domain.CompatForward || mode == domain.CompatFull) ||
			(d.Changes[1].Severity == domain.SeverityBreaking) != (mode == domain.CompatBackward || mode == domain.CompatFull) {
			t.Fatalf("%s: %+v", mode, d.Changes)
		}
	}
}

func TestInvalidPayloadSchemaIsNotAnUnrestrictedPayload(t *testing.T) {
	for _, invalid := range []string{"false", "null", "not-a-schema", "[string]"} {
		doc := composedDoc(invalid, "{}")
		if _, err := openapi.New().Parse(doc); err == nil || !strings.Contains(err.Error(), "application/json") {
			t.Fatalf("unexpected validation for %s: %v", invalid, err)
		}
	}
	const query = "openapi: 3.1.0\npaths: {/records: {get: {parameters: [{in: query, name: key, schema: true}]}}}"
	next := strings.Replace(query, "schema: true", "schema: {pattern: '^abc'}", 1)
	d := compareSchemas(t, query, next, domain.CompatBackward)
	if d.BreakingCount != 1 || d.Changes[0].FieldPath != "query.key" || d.Changes[0].Code != "REQUEST_PATTERN_ADDED" {
		t.Fatalf("missed query constraint: %+v", d.Changes)
	}
	if _, err := openapi.New().Parse(strings.Replace(query, "schema: true", "schema: false", 1)); err == nil || !strings.Contains(err.Error(), "query parameter key") {
		t.Fatalf("unsupported query schema silently dropped: %v", err)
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

func TestStatusRemovalComparesTheReplacementPayload(t *testing.T) {
	const doc = `openapi: 3.1.0
components:
  responses:
    Conflict:
      description: Conflict with error code
      content:
        application/json: {schema: {type: object, required: [code], properties: {code: {type: string}}}}
    Error:
      description: Generic error
      content:
        application/json: {schema: {type: object, properties: {code: {type: string}}}}
paths:
  /items:
    post:
      responses:
`
	response := func(status, name string) string {
		return fmt.Sprintf("        '%s': {$ref: '#/components/responses/%s'}\n", status, name)
	}
	generic := response("default", "Error")
	specific := response("default", "Conflict")
	for _, tc := range []struct {
		name, status, retained string
		weakened               bool
	}{
		{"exact to default", "409", generic, true},
		{"exact to range", "409", response("4XX", "Error") + specific, true},
		{"range to default", "4XX", generic, true},
		{"equivalent range beats default", "409", response("4XX", "Conflict") + generic, false},
		{"unrelated range", "409", response("5XX", "Error"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := doc + tc.retained
			old := next + response(tc.status, "Conflict")
			for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatFull, domain.CompatForward, domain.CompatNone} {
				diff := compareSchemas(t, old, next, mode)
				breaks := tc.weakened && (mode == domain.CompatBackward || mode == domain.CompatFull)
				if diff.IsBreaking != breaks || len(diff.Changes) == 0 || diff.Changes[0].Code != "RESPONSE_STATUS_REMOVED" {
					t.Fatalf("%s: unexpected verdict or missing removal: %+v", mode, diff.Changes)
				}
				if !tc.weakened {
					if len(diff.Changes) != 1 {
						t.Fatalf("%s: unexpected fallback changes: %+v", mode, diff.Changes)
					}
					continue
				}
				if len(diff.Changes) != 2 {
					t.Fatalf("%s: missing fallback change: %+v", mode, diff.Changes)
				}
				ch := diff.Changes[1]
				if ch.Code != "RESPONSE_FIELD_MADE_OPTIONAL" || ch.Operation != "POST /items" || ch.Direction != "response" ||
					ch.Path != "POST /items.response."+tc.status+".body.code" || ch.FieldPath != "code" ||
					(ch.Severity == domain.SeverityBreaking) != breaks {
					t.Fatalf("%s: incorrect fallback change: %+v", mode, ch)
				}
			}
		})
	}
}
