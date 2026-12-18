package wire

import (
	"fmt"
	"maps"
	"reflect"
	"testing"
)

func TestParseCacheRevisionIsolation(t *testing.T) {
	type snapshot = map[string][]byte
	model := []byte("package orders\n//line generated:91\ntype Receipt struct { Detail; Status string `json:\"status\"` }\n")
	detail := []byte("package orders\ntype Detail struct { Label string `json:\"label\"` }")
	v1 := snapshot{"receipt.go": model, "detail.go": detail}
	v2 := snapshot{"receipt.go": model, "name.go": []byte("package orders\ntype Detail struct { Label string `json:\"name\"` }")}
	withCodec := maps.Clone(v2)
	withCodec["codec.go"] = []byte("package orders\nfunc(r Receipt) MarshalJSON() ([]byte,error){ return nil,nil }")
	changedCodec := maps.Clone(withCodec)
	changedCodec["codec.go"] = []byte("package orders\nfunc(r Receipt) MarshalJSON() ([]byte,error){ return []byte(`{}`),nil }")
	broken := maps.Clone(v2)
	broken["name.go"] = []byte("package orders\n//line synthetic:13\ntype Detail {")
	moved := snapshot{"moved.go": model, "name.go": detail}
	other := maps.Clone(v2)
	other["moved.go"] = model
	versions := []snapshot{v1, v2, moved, withCodec, changedCodec, broken, other}
	var cache ParseCache
	for i, from := range versions {
		for j, to := range versions {
			want := Compare(from, to)
			got := cache.Compare(from, to)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%d -> %d: got %+v want %+v", i, j, got, want)
			}
		}
	}
	if len(cache.files) != 7 {
		t.Fatalf("got %d distinct valid files", len(cache.files))
	}
	// Rotate between the two revisions, preserving baseline coordinates.
	cache.bytes = maxCachedSource - 1
	before := cache.set
	fresh := maps.Clone(v1)
	fresh["extra.go"] = []byte("package orders")
	if got, want := cache.Compare(fresh, v2), Compare(fresh, v2); !reflect.DeepEqual(got, want) || before == cache.set {
		t.Fatalf("rotation: got %+v want %+v", got, want)
	}
}

func BenchmarkRepeatedPackage(b *testing.B) {
	v1 := map[string][]byte{}
	for i := range 50 {
		v1[fmt.Sprintf("model%d.go", i)] = fmt.Appendf(nil, "package orders\ntype Receipt%d struct { Label string `json:\"label\"` }\nfunc format%d(r Receipt%d) string { return r.Label }", i, i, i)
	}
	v2 := maps.Clone(v1)
	v2["model3.go"] = []byte("package orders\ntype Receipt3 struct { Label string `json:\"name\"` }")
	for _, name := range []string{"independent", "history"} {
		b.Run(name, func(b *testing.B) {
			var cache *ParseCache
			if name == "history" {
				cache = &ParseCache{}
			}
			b.ReportAllocs()
			for b.Loop() {
				if result := cache.Compare(v1, v2); len(result.Changes) == 0 {
					b.Fatal("missing rename")
				}
			}
		})
	}
}
