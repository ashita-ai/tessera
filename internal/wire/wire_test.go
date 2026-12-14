package wire

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Build source directly from the structs sent through encoding/json so the
// schema being compared and the actual compatibility check cannot diverge.
func model[T any](path string) map[string][]byte {
	var src strings.Builder
	src.WriteString("package example\ntype Message struct {\n")
	for f := range reflect.TypeFor[T]().Fields() {
		fmt.Fprintf(&src, "%s %s %q\n", f.Name, f.Type, string(f.Tag))
	}
	src.WriteString("}\n")
	return map[string][]byte{path: []byte(src.String())}
}

func transfer(t *testing.T, from, to any) error {
	t.Helper()
	data, err := json.Marshal(from)
	if err != nil {
		t.Fatal(err)
	}
	return json.Unmarshal(data, to)
}

func TestCompareLostKeysAndSourceLocations(t *testing.T) {
	type original struct {
		Cursor *string `json:"cursor,omitempty"`
		Memo   string  `json:"memo"`
		Count  int     `json:"count"`
		Ready  bool
	}
	type updated struct {
		Cursor *string `json:"next_cursor,omitempty"`
		Memo   string  `json:"-"`
		Ready  bool
	}
	value := "next"
	var current updated
	if err := transfer(t, original{&value, "test", 7, true}, &current); err != nil || current.Cursor != nil || current.Memo != "" || !current.Ready {
		t.Fatalf("expected silently discarded values, got %+v, %v", current, err)
	}
	var old original
	if err := transfer(t, updated{&value, "unused", true}, &old); err != nil || old.Cursor != nil || old.Count != 0 || !old.Ready {
		t.Fatalf("expected loss in reverse, got %+v, %v", old, err)
	}
	got := Compare(model[original]("pkg/old.go"), model[updated]("pkg/new.go"))
	want := []Change{
		{Package: "example", Type: "Message", Field: "Count", Before: "count", Kind: "removed", BeforeShape: "number", PreviousLocation: "pkg/old.go:5", Location: "pkg/new.go:2"},
		{Package: "example", Type: "Message", Field: "Cursor", Before: "cursor", After: "next_cursor", Kind: "renamed", BeforeShape: "string", AfterShape: "string", PreviousLocation: "pkg/old.go:3", Location: "pkg/new.go:3"},
		{Package: "example", Type: "Message", Field: "Memo", Before: "memo", Kind: "ignored", BeforeShape: "string", PreviousLocation: "pkg/old.go:4", Location: "pkg/new.go:4"},
	}
	if len(got.Issues) != 0 || !slices.Equal(got.Changes, want) {
		t.Fatalf("unexpected changes: %+v", got)
	}
}

func TestCompareOldKeyStillReadable(t *testing.T) {
	type original struct {
		Key       int    `json:"key"`
		Owner     string `json:"owner"`
		Status    string `json:",omitempty"`
		Literal   int    `json:"-,"`
		Discarded string `json:"-"`
	}
	type updated struct {
		Key         *int   `json:"KEY,omitempty"`
		Owner       string `json:"new_owner"`
		LegacyOwner string `json:"owner,omitempty"`
		Current     string `json:"ſtatus"`
		Dash        int    `json:"-,omitempty"`
	}
	var dst updated
	err := transfer(t, original{42, "Ada", "ok", 5, "hidden"}, &dst)
	if err != nil || dst.Key == nil || *dst.Key != 42 || dst.LegacyOwner != "Ada" || dst.Current != "ok" || dst.Dash != 5 {
		t.Fatalf("Go reader should recognize old keys: %+v, %v", dst, err)
	}
	if got := Compare(model[original]("a.go"), model[updated]("b.go")); len(got.Changes)+len(got.Issues) != 0 {
		t.Fatalf("compatible reader: %+v", got)
	}
}

func TestCompareIncompatibleJSONShapes(t *testing.T) {
	type original struct {
		Number int      `json:"count"`
		Values []string `json:"items"`
		Data   []byte   `json:"data"`
		Stable *int     `json:"stable"`
	}
	type updated struct {
		Number int     `json:"count,string"`
		Values []int   `json:"items"`
		Data   [2]byte `json:"data"`
		Stable int64   `json:"stable,omitempty"`
	}
	for _, payload := range []string{`{"count":7}`, `{"items":["a"]}`, `{"data":"AQI="}`} {
		var a original
		var b updated
		if json.Unmarshal([]byte(payload), &a) != nil || json.Unmarshal([]byte(payload), &b) == nil {
			t.Fatalf("expected a rejected value: %s", payload)
		}
	}
	got := Compare(model[original]("a.go"), model[updated]("a.go"))
	var changes []string
	for _, c := range got.Changes {
		if c.Kind != "shape_changed" || c.Candidate || c.Before != c.After {
			t.Fatalf("unexpected verdict: %+v", c)
		}
		changes = append(changes, c.Before+" "+c.BeforeShape+" -> "+c.AfterShape)
	}
	want := []string{"count number -> string", "data string -> array<number>", "items array<string> -> array<number>"}
	if len(got.Issues) != 0 || !slices.Equal(changes, want) {
		t.Fatalf("expected %v, got %+v", want, got)
	}
}

func src(code string) map[string][]byte {
	return map[string][]byte{"model.go": []byte("package model\n" + code)}
}

func TestCompareCandidateRenamesAcrossMessages(t *testing.T) {
	const base = `
type A struct { Members []Person "json:\"members\"" }
type Person struct { Name string }
type B struct { Members []api.Person "json:\"members\"" }
type fields struct { Members *string "json:\"members\"" }
`
	change := strings.NewReplacer("Members", "Contacts", "members", "contacts", "Person", "Contact")
	got := Compare(src(base), src(change.Replace(base)))
	if len(got.Issues) != 0 || len(got.Changes) != 3 {
		t.Fatalf("lost related edits: %+v", got)
	}
	for i, c := range got.Changes {
		if c.Type != []string{"A", "B", "fields"}[i] || c.Field != "Members" || !c.Candidate || c.Kind != "renamed" || c.Before != "members" || c.After != "contacts" {
			t.Fatalf("wrong rename evidence: %+v", c)
		}
	}
}

func TestCompareAvoidsSpeculativeRenames(t *testing.T) {
	const before = "type M struct { One string `json:\"one\"` }"
	for _, tc := range []struct{ name, after string }{
		{"ambiguous new fields", "A string `json:\"a\"`; B string `json:\"b\"`"},
		{"different kind", "Count int `json:\"count\"`"},
		{"unresolved", "Value external.Unknown `json:\"value\"`"},
		{"no longer exported", "one string `json:\"one\"`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Compare(src(before), src("type M struct {"+tc.after+"}"))
			if len(got.Changes) != 1 || got.Changes[0].Kind != "removed" || got.Changes[0].After != "" || got.Changes[0].Candidate {
				t.Fatalf("false rename: %+v", got)
			}
		})
	}
	got := Compare(
		src("type M struct { One string `json:\"one\"`; Two string `json:\"two\"` }"),
		src("type M struct { One string `json:\"updated\"` }"),
	)
	if len(got.Changes) != 2 || got.Changes[0].Kind != "renamed" || got.Changes[1].Kind != "removed" {
		t.Fatalf("one field cannot replace two: %+v", got)
	}
}

func TestCompareCoverageAndCustomCodecs(t *testing.T) {
	const old = "type M struct { ID string `json:\"id\"` }"
	const updated = "type M struct { ID string `json:\"external_id\"` }"
	for _, tc := range []struct{ name, other string }{
		{"pointer codec in sibling", "func (*M) UnmarshalJSON([]byte) error {return nil}"},
		{"text codec", "func (M) MarshalText() ([]byte,error) {return nil,nil}"},
		{"alias receiver", "type Alias = M; func (*Alias) MarshalJSON() ([]byte,error) {return nil,nil}"},
		{"duplicate declaration", old},
		{"unparseable sibling", "//line forged.go:100\ntype Bad {"},
		{"mixed package", "package another"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := src(updated)
			if strings.HasPrefix(tc.other, "package ") {
				files["z.go"] = []byte(tc.other)
			} else {
				files["z.go"] = []byte("package model\n" + tc.other)
			}
			got := Compare(src(old), files)
			if len(got.Changes) != 0 || len(got.Issues) != 1 || got.Issues[0].Location == "" || got.Issues[0].Message == "" || strings.Contains(got.Issues[0].Location, "forged") {
				t.Fatalf("unsafe coverage: %+v", got)
			}
		})
	}
	for _, other := range []string{
		"type M struct { Base; ID string `json:\"id\"` }",
		"type M struct { ID, Alias string `json:\"id\"` }",
		"type M struct { ID string `json:\"id\"` };func (M) MarshalJSON() ([]byte,error) {return nil,nil}",
	} {
		current := strings.Replace(other, "struct {", "struct {\n", 1)
		got := Compare(src(other), src("const Other=1\n"+current))
		if len(got.Changes)+len(got.Issues) != 0 {
			t.Fatalf("unrelated change created noise: %+v", got)
		}
		got = Compare(src(other), src(strings.Replace(current, "id", "updated", 1)))
		if len(got.Changes) != 0 || len(got.Issues) != 1 {
			t.Fatalf("unsupported field changes need coverage: %+v", got)
		}
	}
}

func TestCompareStableShapesAndScope(t *testing.T) {
	a := src("type octet uint8; type ID int64; type M struct { Data []octet `json:\"data\"`; Key ID `json:\"key\"`; Info external.Stream `json:\"details\"` }\ntype Local struct { Ignored string }")
	b := src("type M struct { Data []byte `json:\"data,omitempty\"`; Key *int `json:\"key\"`; Info []string `json:\"details\"` }\ntype Local struct{}")
	for _, filename := range []string{"schema.pb.go", "model_test.go", "unrelated.txt"} {
		a[filename] = []byte("not Go")
		b[filename] = []byte("not Go")
	}
	if got := Compare(a, b); len(got.Changes)+len(got.Issues) != 0 {
		t.Fatalf("compatible or unsupported change: %+v", got)
	}
}

func TestCompareCaseFoldOrder(t *testing.T) {
	type original struct {
		Name string `json:"ALIAS"`
	}
	type updated struct {
		First  int    `json:"alias"`
		Second string `json:"Alias"`
	}
	if err := transfer(t, original{"x"}, &updated{}); err == nil {
		t.Fatal("decoder did not choose the first folded name")
	}
	for range 20 {
		got := Compare(model[original]("a.go"), model[updated]("b.go"))
		if len(got.Changes) != 1 || got.Changes[0].Kind != "shape_changed" || got.Changes[0].After != "alias" {
			t.Fatalf("expected the same first match: %+v", got)
		}
	}
}

func TestCompareMultipleOldKeysFoldToOneField(t *testing.T) {
	type original struct {
		ID    string `json:"id"`
		Other string `json:"ID"`
		Extra int    `json:"extra"`
	}
	type updated struct {
		ID string `json:"id"`
	}
	var dst updated
	if err := transfer(t, original{"primary", "secondary", 3}, &dst); err != nil || dst.ID != "secondary" {
		t.Fatalf("expected the second key to overwrite the first: %+v, %v", dst, err)
	}
	got := Compare(model[original]("a.go"), model[updated]("b.go"))
	if len(got.Issues) != 1 || got.Issues[0].Location != "b.go:3" ||
		!strings.Contains(got.Issues[0].Message, `"ID" and "id"`) || !strings.Contains(got.Issues[0].Message, "Message.ID") {
		t.Fatalf("missing case collision warning: %+v", got)
	}
	if len(got.Changes) != 1 || got.Changes[0].Before != "extra" || got.Changes[0].Kind != "removed" {
		t.Fatalf("should retain unrelated loss and avoid claiming the folded key is unknown: %+v", got)
	}
	if same := Compare(model[original]("a.go"), model[original]("b.go")); len(same.Issues)+len(same.Changes) != 0 {
		t.Fatalf("distinct exact spellings still work: %+v", same)
	}
}

func TestCompareLocationsIgnoreLineDirectives(t *testing.T) {
	const prefix = "//line forged.go:440\n"
	const old = "type M struct {\nID string `json:\"id\"`\n}"
	// src prepends a physical package line to all three inputs.
	got := Compare(src(prefix+old), src(prefix+strings.Replace(old, "id", "identifier", 1)))
	if len(got.Changes) != 1 || got.Changes[0].PreviousLocation != "model.go:4" || got.Changes[0].Location != "model.go:4" {
		t.Fatalf("untrusted source position: %+v", got)
	}
	got = Compare(src(prefix+old), src(prefix+"type M struct {\nID !\n}"))
	if len(got.Issues) != 1 || got.Issues[0].Location != "model.go:4" {
		t.Fatalf("untrusted parse error position: %+v", got)
	}
}
