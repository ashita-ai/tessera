package grpcengine

import (
	"maps"
	"testing"
)

func FuzzBundleRoundTrip(f *testing.F) {
	f.Add("messages.proto", `syntax="proto3"; message Item { string id = 1; }`)
	f.Add("google/protobuf/any.proto", "")
	f.Add("types/你好.proto", "\u0000\n")
	f.Fuzz(func(t *testing.T, path, source string) {
		if len(source) > 64<<10 {
			return
		}
		const root = "orders/api.proto"
		const text = "syntax = \"proto3\";"
		files := map[string]string{path: source}
		first, err := EncodeBundle(root, text, files)
		if err != nil {
			return
		}
		name, body, imports, err := DecodeBundle(first)
		if err != nil || name != root || body != text || !maps.Equal(imports, files) {
			t.Fatalf("invalid round trip: %v", err)
		}
		second, err := EncodeBundle(name, body, imports)
		if err != nil || first != second {
			t.Fatal("inconsistent bundle encoding")
		}
	})
}
