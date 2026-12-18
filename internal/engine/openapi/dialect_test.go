package openapi_test

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestQueryAndReusableMedia(t *testing.T) {
	const spec = `openapi: 3.2.0
paths:
  /search:
    query:
      requestBody:
        content:
          application/json:
            $ref: '#/components/mediaTypes/Search'
      responses:
        '200': {description: OK}
    get: {}
components:
  mediaTypes:
    Search:
      schema:
        type: object
        properties:
          term: {type: string, maxLength: 8}
`
	api := openapi.New()
	sites := openapi.OperationSites(spec)["QUERY /search"]
	if len(sites) != 1 || sites[0].MethodLine != 4 {
		t.Fatal(sites)
	}
	for _, tc := range []struct {
		candidate string
		breaks    bool
	}{
		{strings.Replace(spec, "maxLength: 8", "maxLength: 3", 1), true},
		{strings.Replace(spec, "maxLength: 8", "maxLength: 12", 1), false},
		{strings.Replace(spec, "3.2.0", "3.1.0", 1), true},
	} {
		diff, err := api.Diff(spec, tc.candidate, domain.CompatBackward)
		if err != nil || diff.IsBreaking != tc.breaks || len(diff.Changes) != 1 || diff.Changes[0].Operation != "QUERY /search" {
			t.Fatalf("diff %+v, %v", diff, err)
		}
	}
	if _, err := api.Parse(strings.Split(spec, "      schema:")[0] + "      schema: true\n"); err != nil {
		t.Fatal(err)
	}
}

func TestRejectUnsupported32Features(t *testing.T) {
	for _, body := range []string{
		"additionalOperations: {COPY: {}}",
		"get: {parameters: [{in: querystring, name: q}]}",
		"post: {requestBody: {content: {application/json: {itemSchema: {type: string}}}}}",
		"get: {responses: {'200': {content: {application/json: {itemEncoding: {}}}}}}",
		"get: {responses: {'200': {content: {application/json: {schema: false}}}}}",
		"get: {responses: {'200': {content: {application/json: {$ref: '#/components/mediaTypes/Absent'}}}}}",
	} {
		raw := "openapi: 3.2.0\npaths:\n  /search:\n    " + body
		if _, err := openapi.New().Parse(raw); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}
