package discovery

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

func TestLiteralJSONType(t *testing.T) {
	// Compare with encoding/json, including cases where the token
	// differs from the apparent Go type.
	for expr, v := range map[string]any{
		"42": 42, "(-0.2)": -0.2, "+1": +1, "'x'": 'x',
		"true": true, "false": false, "nil": nil, `"42"`: "42",
		"[]byte{1}": []byte{1}, "[]uint8{}": []uint8{}, "[2]byte{}": [2]byte{},
		"[]string{}": []string{}, "[]any{}": []any{}, "map[string]any{}": map[string]any{},
	} {
		x, err := parser.ParseExpr(expr)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		want := map[byte]string{'n': "null", 't': "boolean", 'f': "boolean", '"': "string", '{': "object", '[': "array"}[data[0]]
		if want == "" {
			want = "number"
		}
		if got := literalJSONType(x); got != want {
			t.Errorf("%s: got %q, encoded as %s", expr, got, data)
		}
	}
}

func TestSkipUnknownResponseValueTypes(t *testing.T) {
	const src = `package catalog
type Amount int
func response(true string) {
 _ = map[string]Amount{"price":42}
 _ = map[string]interface{}{"flag":true, "price":Amount(42), "id":id, "symbol":get(), "items":[]Octet{}, "ok":false}
}`
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found int
	ast.Inspect(f, func(n ast.Node) bool {
		x, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		m := literalResponseMap(fs, x)
		if m == nil {
			t.Fatal("lost keys")
		}
		for key, typ := range m.jsonTypes {
			if key != "ok" || typ != "boolean" {
				t.Fatalf("unexpected inference %q %q", key, typ)
			}
			found++
		}
		return false
	})
	if found != 1 {
		t.Fatal(found)
	}
}
