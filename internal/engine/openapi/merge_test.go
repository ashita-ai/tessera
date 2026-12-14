package openapi

import (
	"encoding/json"
	"gopkg.in/yaml.v3"
	"slices"
	"strings"
	"testing"
)

func TestMergeDocuments(t *testing.T) {
	const before = `{"paths":{"/a":{"get":{"summary":"Read"}}},"tags":["v1"],"x-b":true,"x-big":18446744073709551615}`
	active := strings.Replace(before, "Read", "List", 1)
	proposed := strings.Replace(before, `"x-b":true`, `"x-emoji":"\ud83d\ude03","x-n":null,"x-extra":{"a":false}`, 1)
	got, conflicts, err := MergeDocuments(before, active, proposed, nil)
	if err != nil || len(conflicts) != 0 || !json.Valid([]byte(got)) {
		t.Fatalf("%s %v %v", got, conflicts, err)
	}
	for _, want := range []string{`"List"`, `18446744073709551615`, `"😃"`, `"x-n": null`, `"a": false`} {
		if !strings.Contains(got, want) {
			t.Errorf("lost %s in %s", want, got)
		}
	}
	if strings.Contains(got, `"x-b"`) {
		t.Fatal("restored removed extension")
	}
	// Replaying a draft already included in the active document is a no-op.
	again, conflicts, err := MergeDocuments(before, got, proposed, nil)
	if err != nil || len(conflicts) > 0 || again != got {
		t.Fatalf("replay %v %v %s", conflicts, err, again)
	}
}

func TestMergeYAML(t *testing.T) {
	base := `openapi: 3.0.3
info: {title: Catalog, version: "1"}
paths:
  /books:
    get:
      responses:
        200: {description: ok}
        410: {description: gone}
`
	active := strings.Replace(base, "Catalog", "Library", 1)
	draft := strings.Replace(base, "        410: {description: gone}\n", "", 1)
	result, conflicts, err := MergeDocuments(base, active, draft, nil)
	if err != nil || len(conflicts) != 0 || !strings.Contains(result, "Library") || !strings.Contains(result, "200:") || strings.Contains(result, "410:") {
		t.Fatalf("%q %v %v", result, conflicts, err)
	}
	if _, err := New().Parse(result); err != nil {
		t.Fatal(err)
	}
}

func TestMergeRejectsConflicts(t *testing.T) {
	for _, tc := range []struct {
		base, active, proposed string
		paths                  []string
	}{
		{`{"/a~b":{"name":"X"},"a":[1]}`, `{"/a~b":{"name":"Y"},"a":[1,2]}`, `{"/a~b":{"name":"Z"},"a":[0,1]}`, []string{"/~1a~0b/name", "/a"}},
		{`{"a":{"k":1}}`, `{"a":{"k":2}}`, `{}`, []string{"/a"}},
		{`{"a":{"k":1}}`, `{}`, `{"a":{"k":2}}`, []string{"/a"}},
		{`{}`, `{"a":{"k":1}}`, `{"a":{"j":2}}`, []string{"/a"}},
		{`{"x":null}`, `{}`, `{"x":"null"}`, []string{"/x"}},
	} {
		got, overlaps, err := MergeDocuments(tc.base, tc.active, tc.proposed, nil)
		var paths []string
		for _, o := range overlaps {
			paths = append(paths, o.Path)
		}
		if err != nil || got != "" || !slices.Equal(paths, tc.paths) {
			t.Fatalf("expected %v got %v %s %v", tc.paths, paths, got, err)
		}
	}
	for _, bad := range []string{"k: &k test\na: *k", "k: !!str 3", "k: a\nk: b", "200: x\n'200': y", "{}\n---\n{}", "null", "[1]", "["} {
		if _, _, err := MergeDocuments(bad, "{}", "{}", nil); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func FuzzMergeDocuments(f *testing.F) {
	f.Add(`{"x":"ok","b":[]}`, `{"x":"new","b":[]}`, `{"b":[1]}`)
	f.Add("a: 1", "a: 2", "a: 1\nb: 1")
	f.Fuzz(func(t *testing.T, base, active, proposed string) {
		if len(base)+len(active)+len(proposed) > 8192 {
			t.Skip()
		}
		got, conflicts, err := MergeDocuments(base, active, proposed, nil)
		if err != nil || len(conflicts) > 0 {
			if got != "" {
				t.Error("partial merge")
			}
			return
		}
		var doc yaml.Node
		if err := UnmarshalDocument(got, &doc); err != nil {
			t.Error(err)
		}
		if json.Valid([]byte(active)) && json.Valid([]byte(base)) && json.Valid([]byte(proposed)) && !json.Valid([]byte(got)) {
			t.Fatalf("invalid JSON %s", got)
		}
	})
}

func TestMergeExplicitDecisions(t *testing.T) {
	const base = `{"a":null,"b":{"x":true},"c":[1,2]}`
	const left = `{"b":{"x":false},"c":[1,2,3],"new":true}`
	const right = `{"a":5,"c":[0,1,2],"draft":true}`
	_, overlaps, err := MergeDocuments(base, left, right, nil)
	if err != nil || len(overlaps) != 3 {
		t.Fatalf("%v %v", overlaps, err)
	}
	for _, o := range overlaps {
		if o.Path == "/a" && (o.Base == nil || *o.Base != "null" || o.Active != nil || o.Proposed == nil || *o.Proposed != "5") {
			t.Fatalf("lost null vs missing: %+v", o)
		}
	}
	picks := map[string]string{"/a": "active", "/b": "proposed", "/c": "proposed"}
	merged, unresolved, err := MergeDocuments(base, left, right, picks)
	if err != nil || len(unresolved) != 0 || len(picks) != 3 {
		t.Fatalf("merge %s %v %v", merged, unresolved, err)
	}
	var compact strings.Builder
	for _, s := range strings.Fields(merged) {
		compact.WriteString(s)
	}
	if compact.String() != `{"c":[0,1,2],"draft":true,"new":true}` {
		t.Fatal(merged)
	}
	for _, bad := range []map[string]string{{"/a": "other"}, {"/notthere": "active"}, {"/b/x": "proposed"}, {"/a": ""}} {
		if got, _, err := MergeDocuments(base, left, right, bad); err == nil || got != "" {
			t.Fatalf("accepted %v", bad)
		}
	}
}
