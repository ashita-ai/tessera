package openapi_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// Comparing a schema with itself must never send an unchanged consumer to
// review. Feed the same schema through both variance directions.
func FuzzSchemaIdentity(f *testing.F) {
	for _, schema := range []string{
		`{"type":"object","required":["id"],"properties":{"id":{"type":"integer"}}}`,
		`{"type":["string","null"],"enum":[null,"open","closed"]}`,
		`{"allOf":[{"type":"number","minimum":0},{"type":"integer","maximum":100}]}`,
		`{"anyOf":[{"type":"number","exclusiveMinimum":0},{"type":"integer","exclusiveMaximum":2}]}`,
		`{"type":"array","uniqueItems":true,"items":{"allOf":[{"pattern":"^A"},{"pattern":"Z$"}]}}`,
		`{"type":"array","items":{"oneOf":[{"type":"number"},{"type":"string"}]}}`,
		`{"anyOf":[{"required":["name"]},{"required":["id"]}]}`,
		`{"type":"object","additionalProperties":{"type":"array","items":{"type":"string"}}}`,
		`{"allOf":[{"additionalProperties":{"type":"number"}},{"properties":{"stock":{"type":"integer"}}}]}`,
	} {
		f.Add(schema)
	}
	f.Fuzz(func(t *testing.T, schema string) {
		if len(schema) > 4096 || !json.Valid([]byte(schema)) {
			t.Skip()
		}
		var obj map[string]any
		if json.Unmarshal([]byte(schema), &obj) != nil || obj == nil {
			t.Skip()
		}
		normalized, err := json.Marshal(obj)
		if err != nil {
			t.Skip()
		}
		doc := composedDoc(string(normalized), string(normalized))
		d, err := openapi.New().Diff(doc, doc, domain.CompatFull)
		if err != nil {
			t.Skip()
		}
		if len(d.Changes) != 0 || d.IsBreaking {
			t.Fatalf("self diff: %+v", d.Changes)
		}
	})
}

// Neither arm order nor the names of the fields used as variant tags
// determine compatibility. Keep a second independently nested choice.
func FuzzAlternativeOrder(f *testing.F) {
	f.Add("kind", "book", "movie", true)
	f.Add("type", "x", "", false)
	f.Fuzz(func(t *testing.T, name, left, right string, exclusive bool) {
		if name == "" || left == right || len(name)+len(left)+len(right) > 256 {
			t.Skip()
		}
		arm := func(tag string) string {
			b, err := json.Marshal(map[string]any{"type": "object", "required": []string{name}, "properties": map[string]any{name: map[string]any{"type": "string", "enum": []string{tag}}}})
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		keyword := "anyOf"
		if exclusive {
			keyword = "oneOf"
		}
		doc := func(a, b string) string {
			schema := fmt.Sprintf(`{"type":"object","properties":{"item":{"%s":[%s,%s]},"id":{"anyOf":[{"type":"string"},{"type":"integer"}]}}}`, keyword, arm(a), arm(b))
			return composedDoc(schema, schema)
		}
		d, err := openapi.New().Diff(doc(left, right), doc(right, left), domain.CompatFull)
		if err != nil {
			t.Skip()
		}
		if len(d.Changes) > 0 {
			t.Fatalf("reordering generated %+v", d.Changes)
		}
	})
}
