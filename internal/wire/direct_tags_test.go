package wire

import (
	"reflect"
	"testing"
)

func TestRemovedDirectTagsInOpaqueModel(t *testing.T) {
	old := src("type Session struct {\n" +
		"  Metadata ext.Other `json:\"metadata\"`\n" +
		"  UserID int `json:\"user_id,omitempty\"`\n" +
		"  Guest bool `json:\"is_guest\"`\n" +
		"  Name string `json:\"name\"`\n" +
		"  Label string `json:\"label\"`\n" +
		"  A, B string `json:\"ambiguous\"`\n" +
		"  Raw string `json:\"-\"`\n" +
		"  private string `json:\"private\"`\n" +
		"  Untagged int\n" +
		"  ext.Base\n}")
	next := src("type Session struct {\n" +
		"  Metadata ext.Other `json:\"metadata\"`\n" +
		"  Name string\n" +
		"  Fresh string `json:\"LABEL\"`\n" +
		"  ext.Base\n}")
	got := Compare(old, next)
	want := []RemovedTag{{Key: "user_id", Symbol: "Session.UserID", Base: "model.go:4"}, {Key: "is_guest", Symbol: "Session.Guest", Base: "model.go:5"}}
	if len(got.Changes) != 0 || len(got.Issues) != 1 || !reflect.DeepEqual(got.Issues[0].RemovedTags, want) {
		t.Fatalf("declaration leads %+v", got)
	}
	if r := Compare(next, old); len(r.Issues) != 1 || len(r.Issues[0].RemovedTags) != 0 {
		t.Fatalf("no lost tags in reverse %+v", r)
	}
	dup := src("type Session struct { A int `json:\"a\"` };type Session struct { B int `json:\"b\"` }")
	if r := Compare(dup, next); len(r.Issues) != 1 || len(r.Issues[0].RemovedTags) != 0 {
		t.Fatalf("ambiguous declaration %+v", r)
	}
}
