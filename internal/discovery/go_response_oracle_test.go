package discovery

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"testing"
)

// Compare the keys retained by discovery with encoding/json itself. Generate
// syntax and a matching reflection type from data, never compile source.
// Bound the input set because reflect caches synthesized types permanently.
func TestGoResponseFieldsAgainstEncoder(t *testing.T) {
	names := []string{"title", "author", "Name", "Other", "-", "", "ü", "a-b", "x_y", "0", "x?y", "a,b", "x,omitzero", "value,string", "extra,omitempty"}
	for _, first := range names {
		for _, second := range names {
			for options := range uint8(16) {
				checkResponseFields(t, first, second, options)
			}
		}
	}
}

func checkResponseFields(t *testing.T, a, b string, options uint8) {
	tag := func(name string, bits uint8) reflect.StructTag {
		switch bits & 3 {
		case 1:
			name += ",omitempty"
		case 2:
			name += ",omitzero"
		case 3:
			name += ",string"
		}
		return reflect.StructTag("json:" + strconv.Quote(name))
	}
	one, two := tag(a, options), tag(b, options>>2)
	source := fmt.Sprintf("struct { Name int %q; Other int %q }", one, two)
	fs := token.NewFileSet()
	expr, err := parser.ParseExprFrom(fs, "reply.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	result := describeResponseStruct(fs, "reply.go", nil, expr.(*ast.StructType))
	// Unknown is safer than an incorrect key set.
	if result == nil {
		return
	}
	typ := reflect.StructOf([]reflect.StructField{
		{Name: "Name", Type: reflect.TypeFor[int](), Tag: one},
		{Name: "Other", Type: reflect.TypeFor[int](), Tag: two},
	})
	for _, n := range []int64{0, 42} {
		obj := reflect.New(typ).Elem()
		obj.Field(0).SetInt(n)
		obj.Field(1).SetInt(n)
		encoded, err := json.Marshal(obj.Interface())
		if err != nil {
			t.Fatal(err)
		}
		var actual map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &actual); err != nil {
			t.Fatal(err)
		}
		for key := range result.keys.keys {
			_, present := actual[key]
			if present != (n != 0 || !result.keys.optional[key]) {
				t.Fatalf("%s: unexpected %q in %s", source, key, encoded)
			}
			delete(actual, key)
		}
		if len(actual) != 0 {
			t.Fatalf("%s: missing keys in %s", source, encoded)
		}
	}
}
