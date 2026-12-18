package wire_test

import (
	"encoding/json"
	"image"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/wire"
)

func TestImportedWrapperOracle(t *testing.T) {
	type previous struct {
		image.Point
		Label string `json:"label"`
	}
	type candidate struct {
		image.Point
		Label string `json:"title"`
	}
	point := image.Pt(7, 9)
	decode := func(v, into any) {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(body, into); err != nil {
			t.Fatal(err)
		}
	}
	var old previous
	var next candidate
	decode(candidate{point, "north"}, &old)
	decode(previous{point, "north"}, &next)
	if old.Point != point || next.Point != point || old.Label != "" || next.Label != "" {
		t.Fatal(old, next)
	}
	decode(previous{point, "north"}, &old)
	decode(candidate{point, "north"}, &next)
	if old.Label != "north" || next.Label != "north" {
		t.Fatal(old, next)
	}

	// Mirror the public shape of image.Point without reading a Go installation.
	src := func(key string) map[string][]byte {
		return map[string][]byte{"api/point.go": []byte("package api\nimport pos \"example.com/image\"\ntype Location struct {\n pos.Point\n Label string `json:\"" + key + "\"`\n}")}
	}
	imported := map[string][]byte{"image/point.go": []byte("package image\ntype Point struct { X, Y int }")}
	lookup := func(ref wire.EmbeddedSource) *wire.StablePackage {
		if ref.Type != "Point" || ref.Import != "example.com/image" || ref.Location != "api/point.go:4" {
			t.Fatal(ref)
		}
		return wire.StableEmbeddings(imported, imported)
	}
	cache := &wire.ParseCache{}
	for _, keys := range [][2]string{{"label", "title"}, {"title", "label"}} {
		got := cache.CompareWithImports(src(keys[0]), src(keys[1]), lookup)
		if len(got.Issues) != 0 || len(got.Changes) != 1 {
			t.Fatal(got)
		}
		c := got.Changes[0]
		if c.Kind != "renamed" || c.Before != keys[0] || c.After != keys[1] || c.Field != "Label" || c.Location != "api/point.go:5" || c.PreviousLocation != c.Location {
			t.Fatal(c)
		}
	}
	if got := cache.Compare(src("label"), src("title")); len(got.Issues) != 1 || len(got.Changes) != 0 {
		t.Fatal("cached resolution without current evidence", got)
	}
}

func TestStableImportRejectsUncertainty(t *testing.T) {
	const before = "package api\nimport \"example.com/model\"\ntype Item struct {\n *model.Metadata\n ID string `json:\"id\"`\n}"
	after := strings.Replace(before, "\"id\"", "\"sku\"", 1)
	const plain = "package model\ntype Metadata struct { State string `json:\"state\"` }"
	const other = "package model\ntype Other struct {}"
	const codec = "package model\nfunc (*Metadata) MarshalJSON() ([]byte,error){return nil,nil}"
	pkg := func(typ, sibling string) map[string][]byte {
		return map[string][]byte{"model/m.go": []byte(typ), "model/s.go": []byte(sibling)}
	}
	for _, test := range []struct {
		name, old, next, left, right, wrapper string
		ok                                    bool
	}{
		{"unrelated sibling", plain, plain, other, other + "\nconst X=1", after, true},
		{"old codec", plain, plain, codec, other, after, false},
		{"new codec", plain, plain, other, codec, after, false},
		{"alias codec", plain, plain, other, other + "\ntype A = Metadata\nfunc(A) UnmarshalText([]byte)error{return nil}", after, false},
		{"missing method source", plain, plain, other, "package model\nfunc broken(", after, false},
		{"duplicate", plain, plain, other, other + "\ntype Metadata struct {}", after, false},
		{"different target", plain, plain + " ", other, other, after, false},
		{"wrapper method", plain, plain, other, other, after + "\nfunc (Item) MarshalText()([]byte,error){return nil,nil}", false},
		{"changed pointer", plain, plain, other, other, strings.Replace(after, "*model", "model", 1), false},
		{"changed import", plain, plain, other, other, strings.Replace(after, "example.com", "example.org", 1), false},
		{"new tag", plain, plain, other, other, strings.Replace(after, "*model.Metadata", "*model.Metadata `json:\"data\"`", 1), false},
		{"multiple", plain, plain, other, other, strings.Replace(after, "*model.Metadata", "*model.Metadata\n model.Other", 1), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			pair := wire.StableEmbeddings(pkg(test.old, test.left), pkg(test.next, test.right))
			got := (*wire.ParseCache)(nil).CompareWithImports(map[string][]byte{"api/item.go": []byte(before)}, map[string][]byte{"api/item.go": []byte(test.wrapper)}, func(wire.EmbeddedSource) *wire.StablePackage { return pair })
			if test.ok && (len(got.Issues) != 0 || len(got.Changes) != 1) || !test.ok && (len(got.Issues) != 1 || len(got.Changes) != 0) {
				t.Fatal(got)
			}
		})
	}
	for _, typ := range []string{
		strings.Replace(plain, "state", "id", 1), strings.Replace(plain, "state", "SKU", 1),
		"//go:build linux\n\n" + plain, "package model\ntype Metadata = Other",
		"package model\ntype Metadata struct { Other }", "package model\ntype Metadata interface {}",
		"package model\ntype Metadata[T any] struct { Value T }",
		"package wrong\ntype Metadata struct{}",
	} {
		files := pkg(typ, other)
		pair := wire.StableEmbeddings(files, files)
		got := (*wire.ParseCache)(nil).CompareWithImports(map[string][]byte{"api/item.go": []byte(before)}, map[string][]byte{"api/item.go": []byte(after)}, func(wire.EmbeddedSource) *wire.StablePackage { return pair })
		if len(got.Issues) != 1 || len(got.Changes) != 0 {
			t.Fatal(typ, got)
		}
	}
}
