package openapi_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestParameterContentReferencesAndOverrides(t *testing.T) {
	const doc = `openapi: 3.1.0
components:
  schemas:
    Filter:
      type: object
      properties:
        score: {type: integer, minimum: 0}
        matches: {type: integer, readOnly: true}
  parameters:
    FilterParam:
      in: query
      name: filter
      content:
        application/json: {schema: {$ref: '#/components/schemas/Filter'}}
paths:
  /reviews:
    parameters: [{$ref: '#/components/parameters/FilterParam'}]
    get:
      responses: {200: {description: ok}}
    post:
      parameters: [{in: query, name: filter, schema: {type: string}}]
      responses: {200: {description: ok}}
  /scores:
    get:
      parameters: [{$ref: '#/components/parameters/FilterParam'}]
      responses: {200: {description: ok}}
`
	next := strings.Replace(doc, "minimum: 0", "minimum: 5", 1)
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
		diff := compareSchemas(t, doc, next, mode)
		breaks := mode == domain.CompatBackward || mode == domain.CompatFull
		if diff.IsBreaking != breaks || len(diff.Changes) != 2 {
			t.Fatalf("%s: unexpected changes: %+v", mode, diff.Changes)
		}
		for i, op := range []string{"GET /reviews", "GET /scores"} {
			ch := diff.Changes[i]
			if ch.Operation != op || ch.Direction != "request" || ch.Code != "REQUEST_CONSTRAINT_TIGHTENED" ||
				ch.FieldPath != "query.filter.score" || ch.Path != op+".request.query.filter.score.minimum" ||
				ch.OldValue != "0" || ch.NewValue != "5" || (ch.Severity == domain.SeverityBreaking) != breaks {
				t.Fatalf("%s: incorrect change: %+v", mode, ch)
			}
		}
	}
	parsed, err := openapi.New().Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range parsed.Operations {
		want := []string{"query.filter", "query.filter.score"}
		if op.Key == "POST /reviews" {
			want = []string{"query.filter"}
		}
		if !slices.Equal(op.RequestFields, want) {
			t.Errorf("%s: request fields = %v, want %v", op.Key, op.RequestFields, want)
		}
	}
}

func TestInlineParameterContent(t *testing.T) {
	const doc = `openapi: 3.0.3
paths:
  /reviews:
    get:
      parameters:
        - in: query
          name: filter
          content:
            application/json:
              schema:
                type: object
                properties: {tag: {type: string}}
      responses: {200: {description: ok}}
`
	required := strings.Replace(doc, "properties:", "required: [tag]\n                properties:", 1)
	diff := compareSchemas(t, doc, required, domain.CompatBackward)
	if diff.BreakingCount != 1 || diff.Changes[0].Code != "REQUEST_FIELD_MADE_REQUIRED" || diff.Changes[0].FieldPath != "query.filter.tag" {
		t.Fatalf("missing required query field: %+v", diff.Changes)
	}
	if d := compareSchemas(t, required, doc, domain.CompatBackward); d.IsBreaking {
		t.Fatalf("relaxed query field broke existing callers: %+v", d.Changes)
	}
}

func TestParameterContentValidation(t *testing.T) {
	const prefix = "openapi: 3.1.0\npaths: {/reviews: {get: {parameters: [{in: query, name: filter, "
	const suffix = "}]}}}"
	e := openapi.New()
	for _, invalid := range []string{
		"content: {}",
		"content: {application/json: {}, text/plain: {}}",
		"content: {application/json: {}}, schema: {}",
		"content: {invalid: {}}",
		"content: {application/json: null}",
		"content: {application/json: {schema: false}}",
		"content: {application/json: {schema: {$ref: '#/components/schemas/Missing'}}}",
	} {
		if _, err := e.Parse(prefix + invalid + suffix); err == nil || !strings.Contains(err.Error(), "query parameter filter") {
			t.Errorf("expected contextual error for %s, got %v", invalid, err)
		}
	}
	empty := prefix + "content: {application/json: {}}" + suffix
	explicit := prefix + "content: {application/json: {schema: true}}" + suffix
	if d := compareSchemas(t, empty, explicit, domain.CompatFull); len(d.Changes) != 0 {
		t.Fatalf("unrestricted content changed: %+v", d.Changes)
	}
}
