package wire_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/ashita-ai/tessera/internal/wire"
)

// Construct actual, unrelated Go types for the writer and reader. The type
// sent to encoding/json is also the declaration given to Compare. No fixture
// is compiled from repository source, and no detector output feeds the codec.
type member struct {
	name, tag string
	value     any
}

func envelope(fields ...member) reflect.Value {
	decl := make([]reflect.StructField, len(fields))
	for i, f := range fields {
		decl[i] = reflect.StructField{Name: f.name, Type: reflect.TypeOf(f.value), Tag: reflect.StructTag(fmt.Sprintf("json:%q", f.tag))}
	}
	v := reflect.New(reflect.StructOf(decl)).Elem()
	for i, field := range fields {
		v.Field(i).Set(reflect.ValueOf(field.value))
	}
	return v
}

func single(tag string, value any) reflect.Value {
	return envelope(member{"Value", tag, value})
}

func source(v reflect.Value) map[string][]byte {
	return map[string][]byte{"message.go": []byte(fmt.Sprintf("package api\ntype Message %s\n", v.Type()))}
}

// Compare the value, allowing representational changes such as int32 to
// int64 and a fixed array to a slice. Keep strings distinct from numbers.
func logicalValue(v reflect.Value) any {
	switch {
	case v.Kind() == reflect.Pointer && !v.IsNil():
		return logicalValue(v.Elem())
	case v.CanInt(), v.CanUint():
		return json.Number(fmt.Sprint(v.Interface()))
	case v.Kind() == reflect.Array, v.Kind() == reflect.Slice:
		items := make([]any, v.Len())
		for i := range items {
			items[i] = logicalValue(v.Index(i))
		}
		return items
	default:
		return v.Interface()
	}
}

// Each pair identifies its corresponding business value by position zero,
// independent of any inferred key name. Other fields exercise interference
// and are checked for spurious detector alerts. Always decode into a fresh
// zero value, even if the reader supplies a sample for a reverse transfer.
func observe(t *testing.T, writer, reader reflect.Value) string {
	t.Helper()
	if writer.Field(0).IsZero() {
		t.Fatal("a zero value cannot demonstrate silent loss")
	}
	payload, err := json.Marshal(writer.Interface())
	if err != nil {
		t.Fatal(err)
	}
	dst := reflect.New(reader.Type())
	if err := json.Unmarshal(payload, dst.Interface()); err != nil {
		return "rejected"
	}
	if dst.Elem().NumField() == 0 || dst.Elem().Field(0).IsZero() {
		return "lost"
	}
	if !reflect.DeepEqual(logicalValue(writer.Field(0)), logicalValue(dst.Elem().Field(0))) {
		return "wrong"
	}
	return "kept"
}

func TestCompareJSONOracle(t *testing.T) {
	// A curated regression matrix, not an estimate of production prevalence.
	// One count per edit, including the bidirectional byte-array case.
	id := member{"ID", "id", "book-47"}
	count := member{"Count", "count", 11}
	unitName := "copies"
	unit := member{"Unit", "unit", unitName}
	edits := []struct {
		name           string
		writer, reader reflect.Value
	}{
		{"add optional field", envelope(id), envelope(id, member{"Note", "note,omitempty", ""})},
		{"reordered siblings", envelope(id, count, unit), envelope(id, unit, count)},
		{"Go identifier only", envelope(count), envelope(member{"Quantity", "count", 0})},
		{"reader accepts legacy key", envelope(id), envelope(member{"LegacyID", "id", ""}, member{"ID", "book_id", ""})},
		{"exact match beside folded alias", envelope(id), envelope(id, member{"NumericID", "ID", 0})},
		{"case-insensitive key", single("Currency", "EUR"), single("currency", "")},
		{"unicode fold", single("key", "edit"), single("KEY", "")},
		{"default field name", single("Value", true), single(",omitempty", false)},
		{"omit zero policy", single("active,omitempty", true), single("active,omitzero", false)},
		{"add pointer", single("title", "guide"), single("title", new(string))},
		{"remove non-null pointer", single("unit", &unitName), single("unit", "")},
		{"wider integer", single("count", int8(42)), single("count", int64(0))},
		{"wider quoted integer", single("count,string", int16(-1000)), single("count,string", int64(0))},
		{"widen unsigned to signed", single("size", uint16(60000)), single("size", int32(0))},
		{"array to slice", single("labels", [2]string{"one", "two"}), single("labels", []string{})},
		{"byte array to byte slice", single("data", [3]byte{0, 42, 255}), single("data", []byte{0, 42, 255})},
		{"string option ignored for list", single("parts", []int{4, 9}), single("parts,string", []int{})},
		{"map optional", single("prices", map[string]int{"book": 15}), single("prices,omitempty", map[string]int{})},
		{"literal dash key", single("-,", "dash"), single("-,omitempty", "")},
		{"rename key and Go field", envelope(id, count), envelope(member{"BookID", "book_id", ""}, count, member{"Note", "note", ""})},
		{"ignore key", envelope(id, count), envelope(member{"ID", "-", ""}, count)},
		{"remove field", envelope(count), envelope()},
		{"folded keys overwrite", envelope(id, member{"Second", "ID", "book-98"}), envelope(id)},
		{"quoted string becomes plain", single("title,string", "book"), single("title", "")},
		{"plain integer becomes quoted", single("count", 42), single("count,string", 0)},
		{"boolean becomes integer", single("active", true), single("active", 0)},
		{"list elements", single("ids", []int{23}), single("ids", []string{})},
		{"object becomes scalar", single("labels", map[string]string{"env": "test"}), single("labels", "")},
		{"integer overflow", single("size", int64(1<<40)), single("size", int32(0))},
		{"quoted integer overflow", single("size,string", int64(256)), single("size,string", int8(0))},
		{"signed to unsigned", single("delta", int32(-5)), single("delta", uint64(0))},
		{"fractional to integer", single("amount", 1.25), single("amount", int32(0))},
		{"fixed array truncation", single("rgb", [3]int{4, 5, 6}), single("rgb", [2]int{})},
		{"map value changes", single("labels", map[string]string{"edition": "first"}), single("labels", map[string]int{})},
		{"map keys unchanged", single("labels", map[string]string{"edition": "first"}), single("labels,omitempty", map[string]string{})},
		{"narrow map values", single("ids", map[string]int64{"book": 400}), single("ids", map[string]int8{})},
		{"narrow slice values", single("ids", []int64{400}), single("ids", []int8{})},
		{"widen slice values", single("ids", []int8{40}), single("ids", []int64{})},
		{"string to base64 bytes", single("token", "not base64!"), single("token", []byte{})},
	}
	counts := map[string]int{}
	seen := map[[2]reflect.Type]bool{}
	for _, e := range edits {
		t.Run(e.name, func(t *testing.T) {
			pair := [2]reflect.Type{e.writer.Type(), e.reader.Type()}
			if seen[pair] {
				t.Fatal("duplicate schema pair")
			}
			seen[pair] = true
			state := observe(t, e.writer, e.reader)
			got := wire.Compare(source(e.writer), source(e.reader))
			counts[state]++
			switch e.name {
			case "byte array to byte slice":
				if state != "kept" || observe(t, e.reader, e.writer) != "rejected" || len(got.Changes) != 1 || len(got.Issues) != 0 {
					t.Fatalf("expected reverse-only incompatibility, forward %s, got %+v", state, got)
				}
				w := wire.Example(got.Changes[0])
				if w == nil || w.Direction != "new_to_old" || json.Unmarshal([]byte(w.Payload), reflect.New(e.writer.Type()).Interface()) == nil ||
					json.Unmarshal([]byte(w.Payload), reflect.New(e.reader.Type()).Interface()) != nil {
					t.Fatalf("expected a reproducible reverse witness, got %+v", w)
				}
			case "folded keys overwrite":
				if state != "wrong" || len(got.Issues) != 1 || len(got.Changes) != 0 {
					t.Fatalf("expected collision issue for overwritten value, observed %s, got %+v", state, got)
				}
			default:
				want := 0
				if state != "kept" {
					want = 1
				}
				if len(got.Issues) != 0 || len(got.Changes) != want || want == 1 && got.Changes[0].Field != e.writer.Type().Field(0).Name {
					t.Fatalf("codec %s, detector %+v", state, got)
				}
			}
		})
	}
	t.Logf("old writer to new reader, %d distinct edits: %v", len(seen), counts)
}

func TestCompareEmbeddedStructsJSONOracle(t *testing.T) {
	// 1. Compatible refactor: extracting a direct field into an embedded Base struct.
	t.Run("extract field into embedded base is compatible", func(t *testing.T) {
		type oldMsg struct {
			ID    string `json:"id"`
			Extra string `json:"extra"`
		}
		type base struct {
			ID string `json:"id"`
		}
		type newMsg struct {
			base
			Extra string `json:"extra"`
		}
		payload, err := json.Marshal(oldMsg{ID: "ord-1", Extra: "ok"})
		if err != nil {
			t.Fatal(err)
		}
		var dst newMsg
		if err := json.Unmarshal(payload, &dst); err != nil || dst.ID != "ord-1" || dst.Extra != "ok" {
			t.Fatalf("oracle failed to decode into embedded struct: %+v %v", dst, err)
		}
		before := map[string][]byte{"m.go": []byte("package api\ntype Message struct { ID string `json:\"id\"`; Extra string `json:\"extra\"` }\n")}
		after := map[string][]byte{"m.go": []byte("package api\ntype base struct { ID string `json:\"id\"` }\ntype Message struct { base; Extra string `json:\"extra\"` }\n")}
		if got := wire.Compare(before, after); len(got.Issues) != 0 || len(got.Changes) != 0 {
			t.Fatalf("compatible embed refactor flagged: %+v", got)
		}
	})

	// 2. Direct field shadowing an embedded field wins per encoding/json rules.
	t.Run("shallow field shadows promoted field", func(t *testing.T) {
		type base struct {
			ID int `json:"id"`
		}
		type oldMsg struct {
			base
			ID string `json:"id"`
		}
		type newMsg struct {
			base
			ID int `json:"id"`
		}
		payload, err := json.Marshal(oldMsg{ID: "abc"})
		if err != nil {
			t.Fatal(err)
		}
		var dst newMsg
		if err := json.Unmarshal(payload, &dst); err == nil {
			t.Fatalf("expected encoding/json to reject string into shadowed int: %+v", dst)
		}
		before := map[string][]byte{"m.go": []byte("package api\ntype base struct { ID int `json:\"id\"` }\ntype Message struct { base; ID string `json:\"id\"` }\n")}
		after := map[string][]byte{"m.go": []byte("package api\ntype base struct { ID int `json:\"id\"` }\ntype Message struct { base; ID int `json:\"id\"` }\n")}
		got := wire.Compare(before, after)
		if len(got.Issues) != 0 || len(got.Changes) != 1 || got.Changes[0].Kind != "shape_changed" || got.Changes[0].Before != "id" {
			t.Fatalf("expected shadowed shape change, got %+v", got)
		}
	})

	// 3. Same-depth tagged promoted field beats untagged promoted field.
	t.Run("tagged beats untagged at same embed depth", func(t *testing.T) {
		type untaggedBase struct {
			Title int
		}
		type taggedBase struct {
			Heading string `json:"Title"`
		}
		type oldMsg struct {
			untaggedBase
			taggedBase
		}
		type newMsg struct {
			Title int `json:"Title"`
		}
		payload, err := json.Marshal(oldMsg{untaggedBase: untaggedBase{Title: 7}, taggedBase: taggedBase{Heading: "hello"}})
		if err != nil {
			t.Fatal(err)
		}
		var dst newMsg
		if err := json.Unmarshal(payload, &dst); err == nil {
			t.Fatalf("expected encoding/json to serialize tagged string and reject int decode: %s", payload)
		}
		before := map[string][]byte{"m.go": []byte("package api\ntype untaggedBase struct { Title int }\ntype taggedBase struct { Heading string `json:\"Title\"` }\ntype Message struct { untaggedBase; taggedBase }\n")}
		after := map[string][]byte{"m.go": []byte("package api\ntype Message struct { Title int `json:\"Title\"` }\n")}
		got := wire.Compare(before, after)
		if len(got.Issues) != 0 || len(got.Changes) != 1 || got.Changes[0].Kind != "shape_changed" || got.Changes[0].BeforeShape != "string" || got.Changes[0].AfterShape != "number" {
			t.Fatalf("expected string->number shape change, got %+v", got)
		}
	})

	// 4. Multi-level pointer embedding up to depth 4 matches encoding/json.
	t.Run("depth 4 pointer embedding detects removed promoted key", func(t *testing.T) {
		type l4 struct {
			Token string `json:"token"`
		}
		type l3 struct{ *l4 }
		type l2 struct{ l3 }
		type l1 struct{ *l2 }
		type oldMsg struct {
			l1
			Extra string `json:"extra"`
		}
		type newMsg struct {
			Extra string `json:"extra"`
		}
		payload, err := json.Marshal(oldMsg{l1: l1{l2: &l2{l3: l3{l4: &l4{Token: "secret"}}}}, Extra: "x"})
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(payload, &raw); err != nil || raw["token"] != "secret" {
			t.Fatalf("expected depth-4 token in JSON payload, got %s", payload)
		}
		before := map[string][]byte{"m.go": []byte("package api\ntype l4 struct { Token string `json:\"token\"` }\ntype l3 struct { *l4 }\ntype l2 struct { l3 }\ntype l1 struct { *l2 }\ntype Message struct { l1; Extra string `json:\"extra\"` }\n")}
		after := map[string][]byte{"m.go": []byte("package api\ntype Message struct { Extra string `json:\"extra\"` }\n")}
		got := wire.Compare(before, after)
		if len(got.Issues) != 0 || len(got.Changes) != 1 || got.Changes[0].Kind != "removed" || got.Changes[0].Before != "token" {
			t.Fatalf("expected removed depth-4 field, got %+v", got)
		}
	})
}
