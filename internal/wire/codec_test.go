package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCodecOnlyEdit(t *testing.T) {
	const model = "package catalog\ntype Book struct { Title string `json:\"title\"` }\n"
	const codec = `package catalog
type Local = Book
type Alias = Local
//line external.go:88
func (*Alias) UnmarshalJSON(data []byte) error {
	return read(data, "title")
}
func (Book) MarshalJSON() ([]byte, error) { return send("title") }
`
	files := func(s string) map[string][]byte {
		return map[string][]byte{"model.go": []byte(model), "codec.go": []byte(s)}
	}
	before := files(codec)
	next := files(strings.Replace(codec, "title", "sensitive-value", 1))
	r := Compare(before, next)
	if len(r.Changes) != 0 || len(r.Issues) != 1 || r.Issues[0].Location != "model.go:2" || len(r.Issues[0].Codecs) != 2 {
		t.Fatalf("expected one gap for Book: %+v", r)
	}
	changed, unchanged := r.Issues[0].Codecs[0], r.Issues[0].Codecs[1]
	if !changed.Changed || changed.Method != "UnmarshalJSON" || changed.Base != "codec.go:5" || changed.Target != "codec.go:5" || changed.TargetEnd != 7 || unchanged.Method != "MarshalJSON" || unchanged.Changed {
		t.Fatalf("wrong physical method evidence: %+v", r)
	}
	data, err := json.Marshal(r)
	if err != nil || strings.Contains(string(data), "sensitive-value") || strings.Contains(string(data), "external.go") {
		t.Fatalf("unexpected source in report %s, %v", data, err)
	}
	after := files(strings.Replace(codec, "return read", "// comments and formatting\n  return   read", 1) + "\nconst Unrelated = 4")
	after["moved.go"] = after["codec.go"]
	delete(after, "codec.go")
	if r := Compare(before, after); len(r.Changes)+len(r.Issues) != 0 {
		t.Fatalf("unrelated change: %+v", r)
	}
}

func TestCodecSetChanges(t *testing.T) {
	const model = "type M struct { ID int `json:\"id\"` }\n"
	const encoder = "func (M) MarshalText() ([]byte, error) {return nil,nil}\n"
	const decoder = "func (*M) UnmarshalText([]byte) error {return nil}\n"
	a, b := src(model+encoder), src(model+encoder+decoder)
	for _, add := range []bool{true, false} {
		r := Compare(a, b)
		if len(r.Issues) != 1 || len(r.Issues[0].Codecs) != 2 {
			t.Fatalf("changed set: %+v", r)
		}
		m := r.Issues[0].Codecs[0]
		if !m.Changed || m.Method != "UnmarshalText" || (m.Base == "") != add || (m.Target != "") != add {
			t.Fatalf("wrong version: %+v", m)
		}
		a, b = b, a
	}
	b["variant.go"] = []byte("package model\n" + encoder)
	r := Compare(a, b)
	if len(r.Issues) != 1 || len(r.Issues[0].Codecs) != 2 || r.Issues[0].Codecs[0].Target != "" || !r.Issues[0].Codecs[0].Ambiguous {
		t.Fatalf("picked one of two methods: %+v", r)
	}
	cycle := "type A = B; type B = A; func (A) MarshalJSON() {}"
	if r := Compare(src(model+cycle), src(model+cycle+"\nconst Unrelated=1")); len(r.Issues)+len(r.Changes) != 0 {
		t.Fatalf("alias cycle: %+v", r)
	}
}
