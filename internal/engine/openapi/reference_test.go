package openapi

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

const brokenSpec = `openapi: 3.0.3
paths:
  /a:
    get:
      x-ignore: {$ref: '#/components/schemas/Lost'}
      responses:
        default:
          content:
            application/json:
              example: {$ref: '#/components/schemas/Lost'}
              schema: {$ref: '#/components/schemas/Lost'}
`

func TestReferenceSitesFollowPointerAcrossPaths(t *testing.T) {
	// The candidate uses the same unresolved pointer on a second path.
	// Ignore both paths, including all methods in the baseline versions.
	before := brokenSpec + `  /b: {post: {}}
  /c: {delete: {}}
`
	after := brokenSpec + strings.Replace(brokenSpec, "openapi: 3.0.3\npaths:\n  /a:", "  /b:", 1)
	_, err := New().Diff(before, after, domain.CompatBackward)
	lines, changes, n := DiagnoseMissingSchema(before, after, err, true)
	if !slices.Equal(lines, []int{11}) || n != 2 || len(changes) != 1 || changes[0].Operation != "DELETE /c" {
		t.Fatalf("wrong locations or exclusions %v %d %+v", lines, n, changes)
	}
	_, err = New().Parse(after)
	lines, changes, n = DiagnoseMissingSchema("", after, err, false)
	if !slices.Equal(lines, []int{11, 20}) || n != 0 || len(changes) != 0 {
		t.Fatalf("new spec %v %d %+v", lines, n, changes)
	}
}

func TestReferenceSitesRequireLocalResolverError(t *testing.T) {
	for _, doc := range []string{
		strings.ReplaceAll(brokenSpec, "#/components/schemas/Lost", "private.yaml#/Lost"),
		strings.ReplaceAll(brokenSpec, "#/components/schemas/Lost", "https://example.invalid/schemas/Lost"),
		strings.ReplaceAll(brokenSpec, "#/components/schemas/Lost", "#/components/schemas/a~1b"),
		strings.ReplaceAll(brokenSpec, "#/components/schemas/Lost", "#/components/schemas/Indirect") + "components: {schemas: {Indirect: {$ref: '#/components/schemas/Lost'}}}\n",
		strings.Replace(brokenSpec, "get:", "get: &alias", 1),
	} {
		_, err := New().Parse(doc)
		if err == nil {
			t.Fatal("expected rejected document")
		}
		if lines, hints, n := DiagnoseMissingSchema("", doc, err, false); len(lines)+len(hints)+n != 0 {
			t.Fatalf("unexpected diagnostic for %s", doc)
		}
	}
	_, err := New().Parse(brokenSpec)
	if lines, _, _ := DiagnoseMissingSchema("", brokenSpec, errors.New(err.Error()), false); len(lines) != 0 {
		t.Fatal("treated arbitrary error text as evidence")
	}
}

func TestReferenceHintsRequireIndependentPaths(t *testing.T) {
	before := brokenSpec + "  /unrelated: {put: {}}\n"
	_, err := New().Parse(before)
	for _, candidate := range []string{
		"openapi: [",
		brokenSpec + "  /a: {}\n",
		brokenSpec + "  /b: {get: {responses: invalid}}\n",
		brokenSpec + "  /b: &alias {get: {}}\n",
		brokenSpec + "  /b: {$ref: '#/paths/~1a'}\n",
		brokenSpec + "  /b: {$ref: 'local.yaml'}\n",
		// A second, unrelated failure under a different path.
		brokenSpec + strings.ReplaceAll(strings.Replace(brokenSpec, "openapi: 3.0.3\npaths:\n  /a:", "  /b:", 1), "Lost", "Another"),
	} {
		lines, hints, n := DiagnoseMissingSchema(before, candidate, err, true)
		if !slices.Equal(lines, []int{11}) || len(hints)+n != 0 {
			t.Fatalf("partial verdict for %s: %v %d %+v", candidate, lines, n, hints)
		}
	}
}

// A corrupt or partially edited neighboring operation can suppress a
// provisional hint. It must never cause the excluded path to appear in one.
func FuzzMissingSchemaHints(f *testing.F) {
	f.Add("  /c: {get: {}}\n")
	f.Add("  /a: {get: {}}\n")
	f.Add("  /a: &key {get: {}}\n  /b: *key\n")
	f.Add("  /b: {get: {responses: {200: {description: OK}}}}\n")
	f.Add("  /a: {$ref: '#/paths/~1b'}\n")
	before := brokenSpec + "  /books: {post: {}}\n"
	_, err := New().Parse(before)
	f.Fuzz(func(t *testing.T, extra string) {
		if len(extra) > 2048 {
			t.Skip()
		}
		lines, hints, n := DiagnoseMissingSchema(before, brokenSpec+extra, err, true)
		if !slices.Equal(lines, []int{11}) {
			t.Fatalf("lost baseline reference: %v", lines)
		}
		for _, hint := range hints {
			if n == 0 || hint.Severity != domain.SeverityBreaking || hint.Operation != "POST /books" {
				t.Fatalf("unsound hint: %+v", hint)
			}
		}
	})
}

func TestSiblingComponentDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		ref string
		ok  bool
	}{
		{"private.yaml#/components/schemas/Item", true},
		{"./private.yaml#/components/schemas/Other", true},
		{"../private.yaml#/components/schemas/Item", false},
		{"/private.yaml#/components/schemas/Item", false},
		{"file:///private.yaml#/components/schemas/Item", false},
		{"https://example.invalid/private.yaml#/components/schemas/Item", false},
		{"private.yaml?secret=value#/components/schemas/Item", false},
		{"path/private.yaml#/components/schemas/Item", false},
		{"private.yaml#/components/schemas/with~1slash", false},
		{"private.yaml#/other/Item", false},
	} {
		raw := strings.ReplaceAll(brokenSpec, "#/components/schemas/Lost", tc.ref)
		_, err := New().Parse(raw)
		if err == nil {
			t.Fatal("resolved sibling", tc.ref)
		}
		name, lines := SiblingReferenceSites(raw, err)
		if tc.ok {
			if name != "private.yaml" || !slices.Equal(lines, []int{11}) {
				t.Fatal(name, lines)
			}
		} else if name != "" || len(lines) > 0 {
			t.Fatal("unsafe reference", tc.ref)
		}
		if _, lines = SiblingReferenceSites(raw, errors.New(err.Error())); len(lines) > 0 {
			t.Fatal("used diagnostic string")
		}
	}
}
