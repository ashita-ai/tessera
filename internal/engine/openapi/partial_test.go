package openapi

import (
	"strconv"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestCompareUnambiguousPaths(t *testing.T) {
	const before = `openapi: 3.0.3
paths:
  /a: {get: {}}
  "/a": {post: {}}
  /b: {delete: {}}
  /independent: {get: {}}
  /orders:
    post:
      parameters:
        - {in: query, name: q, schema: {$ref: '#/components/schemas/Search'}}
components:
  schemas:
    Search: {type: string}
`
	const after = `{"openapi":"3.0.3","paths":{
  "/a":{"put":{}},
  "/b":{"get":{}},
  "/b":{"patch":{}},
  "/added":{"post":{}},
  "/orders":{"post":{"parameters":[
    {"in":"query","name":"q","schema":{"$ref":"#/components/schemas/Search"}},
    {"in":"query","name":"optional"}
  ]}}
},"components":{"schemas":{"Search":{"type":"string","maxLength":10}}}}`
	got, omitted := CompareUnambiguousPaths(before, after)
	if omitted != 2 || len(got) != 2 ||
		got[0].Code != "ENDPOINT_REMOVED" || got[0].Operation != "GET /independent" ||
		got[1].Code != "REQUEST_CONSTRAINT_TIGHTENED" || got[1].Operation != "POST /orders" {
		t.Fatalf("excluded %d, changes %+v", omitted, got)
	}
	for _, ch := range got {
		if ch.Severity != domain.SeverityBreaking {
			t.Errorf("non-breaking diagnostic: %+v", ch)
		}
	}
	if _, err := New().Diff(before, after, domain.CompatBackward); err == nil {
		t.Fatal("partial comparison must not relax the strict diff")
	}
}

func TestCompareUnambiguousPathsNoWinner(t *testing.T) {
	const duplicate = `{"openapi":"3.1.0","paths":{"/items":{"get":{}},"/items":{"post":{}},"/items":{"delete":{}}}}`
	const unique = `openapi: 3.1.0
paths: {/items: {patch: {}}}`
	const empty = `openapi: 3.1.0
paths: {}`
	for _, pair := range [][2]string{
		{duplicate, unique}, {unique, duplicate}, {duplicate, empty},
		{empty, duplicate}, {duplicate, duplicate},
	} {
		if got, omitted := CompareUnambiguousPaths(pair[0], pair[1]); omitted != 1 || got != nil {
			t.Fatalf("expected one excluded path and no hints: %d, %+v", omitted, got)
		}
	}
	if got, omitted := CompareUnambiguousPaths(unique, empty); omitted != 0 || got != nil {
		t.Fatalf("ordinary documents should use strict diff only: %d, %+v", omitted, got)
	}
}

func TestCompareUnambiguousPathsMalformedRemovals(t *testing.T) {
	const start = "openapi: 3.1.0\npaths:\n  /dup: {get: {}}\n  /dup: {post: {}}\n  /live: "
	const old = start + "{get: {responses: {200: {content: {application/json: {schema: {type: string}}}}}}}"
	for _, item := range []string{
		"{GET: {}}",
		"{get: {responses: []}}",
		"{get: {responses: {200: null}}}",
		"{get: {responses: {' 200': {}}}}",
		"{get: {responses: {200: {content: []}}}}",
		"{get: {responses: {200: {content: {application/json: null}}}}}",
	} {
		if changes, omitted := CompareUnambiguousPaths(old, start+item); omitted != 0 || len(changes) > 0 {
			t.Errorf("malformed %s produced removal hints: %+v", item, changes)
		}
	}
}

func TestCompareUnambiguousPathsRejectsUnsafeInputs(t *testing.T) {
	const old = "openapi: 3.0.3\npaths:\n  /items: {get: {}}\n  /items: {post: {}}\n  /live: {get: {}}\n"
	const next = "openapi: 3.0.3\npaths:\n  /items: {delete: {}}\n"
	var wide strings.Builder
	for i := range 6000 {
		wide.WriteString("  /" + strconv.Itoa(i) + ": {}\n")
	}
	for name, invalid := range map[string]string{
		"repeated paths section":       next + "paths: {}",
		"other repeated top-level key": next + "openapi: 3.0.3",
		"nested duplicate":             next + "  /live: {get: {}, get: {}}",
		"duplicate in excluded copy":   next + "  /items: {get: {}, get: {}}",
		"other parse error":            next + "  /live: {$ref: '#/components/pathItems/Missing'}",
		"error in excluded copy":       next + "  /items: {$ref: '#/components/pathItems/Missing'}",
		"anchor in omitted path":       next + "  /items: &copy {get: {}}",
		"alias":                        next + "  /live: &entry {get: {}}\n  /else: *entry",
		"merge":                        next + "  /live: {<<: {get: {}}}",
		"explicit tag":                 next + "  /live: !!map {get: {}}",
		"path ref in unused component": next + "components: {pathItems: {X: {$ref: '#/paths/~1items'}}}",
		"escaped path ref":             next + "x-copy: {$ref: '#/%70aths/~1items'}",
		"link to omitted path":         next + "x-link: {operationRef: '#/paths/~1items/get'}",
		"external reference":           next + "x-copy: {$ref: 'other.yaml#/paths/~1items'}",
		"nonliteral path":              next + "  ? [one, two]\n  : {get: {}}",
		"not a path":                   next + "  items: {get: {}}",
		"not a literal route":          next + "  '/live?key=value': {get: {}}",
		"non-mapping path item":        next + "  /live: null",
		"non-mapping method":           next + "  /live: {get: []}",
		"missing paths":                "openapi: 3.1.0",
		"invalid paths":                "openapi: 3.0.3\npaths: []",
		"missing version":              "paths: {}",
		"trailing document":            next + "---\npaths: {}",
		"syntax error":                 next + "  /bad: [",
		"too deep":                     next + "x-data: " + strings.Repeat("[", 129) + strings.Repeat("]", 129),
		"too wide":                     next + wide.String(),
		"too large":                    next + strings.Repeat(" ", partialDocumentLimit),
	} {
		t.Run(name, func(t *testing.T) {
			if changes, excluded := CompareUnambiguousPaths(old, invalid); changes != nil || excluded != 0 {
				t.Fatalf("unsafe diagnostic: %d, %+v", excluded, changes)
			}
		})
	}
}
