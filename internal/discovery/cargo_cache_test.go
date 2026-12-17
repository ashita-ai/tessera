package discovery

import (
	"io/fs"
	"regexp"
	"testing"
	"testing/fstest"
)

func TestCargoCacheScan(t *testing.T) {
	const signature = "Signature: 8a477f597d28d172789f06886806bc55\n"
	for _, tc := range []struct {
		name, tag      string
		manifest, skip bool
	}{
		{"cargo", signature + "# created by cargo", true, true},
		{"source", "", true, false},
		{"unmarked", "Signature: unrelated", true, false},
		{"no manifest", signature, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fstest.MapFS{"app/target/jobs.rs": &fstest.MapFile{Data: []byte("fn main(){}")}}
			if tc.manifest {
				root["app/Cargo.toml"] = &fstest.MapFile{}
			}
			if tc.tag != "" {
				root["app/target/CACHEDIR.TAG"] = &fstest.MapFile{Data: []byte(tc.tag)}
			}
			tree := newScanTree(root)
			names, err := fs.ReadDir(tree, "app/target")
			if err != nil || (len(names) == 0) != tc.skip {
				t.Fatal(names, err)
			}
			if _, err := fs.ReadFile(tree, "app/target/jobs.rs"); err != nil {
				t.Fatalf("explicit read: %v", err)
			}
		})
	}
}

func TestRustCrateBoundaries(t *testing.T) {
	rx := regexp.MustCompile(`\baxum\b`)
	for _, src := range []string{"", "axum", "axum2", "my_axum", "axum::routing", "axum2 axum", "axum_axum", "axumish::axum", "éaxum", "axumaxum"} {
		if hasRustCrate(src, "axum") != rx.MatchString(src) {
			t.Errorf("mismatched boundary %q", src)
		}
	}
}
