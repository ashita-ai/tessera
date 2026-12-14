package discovery

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

func TestProtoImportsLinkTransitive(t *testing.T) {
	rootPath := filepath.Join(t.TempDir(), "warehouse")
	if err := os.Mkdir(rootPath, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const main = "api/stock.proto"
	files := map[string]string{
		main: `syntax = "proto3";
			// import "missing.proto";
			import 'input.proto';
			import "warehouse/api/output.proto";
			service Warehouse { rpc Lookup(Input) returns (Output); }`,
		"api/input.proto": `syntax = "proto3";
			import public "shared/item.proto";
			message Input { Item query = 1; }`,
		"api/output.proto": `syntax = "proto3";
			import "shared/item.proto";
			message Output { repeated Item matches = 1; }`,
		"src/shared/item.proto": `syntax = "proto3";
			import "google/protobuf/timestamp.proto";
			message Item { google.protobuf.Timestamp created = 1; }`,
		"other/input.proto":               "invalid and unreferenced",
		"google/protobuf/timestamp.proto": "must not shadow the linked descriptor",
	}
	p := newProtoImports(root, files)
	got, deps, err := p.resolve(main, files[main])
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"input.proto":                files["api/input.proto"],
		"warehouse/api/output.proto": files["api/output.proto"],
		"shared/item.proto":          files["src/shared/item.proto"],
	}
	if !maps.Equal(got, want) || !slices.Equal(deps, []string{"api/input.proto", "api/output.proto", "src/shared/item.proto"}) {
		t.Fatalf("unexpected imports %v, paths %v", got, deps)
	}
	bundle, err := grpcengine.EncodeBundle(main, files[main], got)
	if err != nil {
		t.Fatal(err)
	}
	linked, err := grpcengine.CompileBundle(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if linked.Services().Len() != 1 || linked.Services().Get(0).Methods().Get(0).Output().Name() != "Output" {
		t.Fatalf("wrong linked service: %v", linked.Services())
	}
}

func TestProtoImportsOnlyAdmitted(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ignored.proto"), []byte("message Private {}"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	p := newProtoImports(root, map[string]string{"../outside.proto": ""})
	for _, name := range []string{"ignored.proto", "../outside.proto", "/tmp/bad.proto", "c:\\bad.proto", "a//b.proto", "https://example.org/root.proto"} {
		_, _, err := p.resolve("main.proto", fmt.Sprintf("import %q;", name))
		if err == nil || !strings.Contains(err.Error(), "main.proto:1:") {
			t.Errorf("import %q: expected line diagnostic, got %v", name, err)
		}
	}
}

func TestProtoImportsFailures(t *testing.T) {
	const main = "api/main.proto"
	for _, tc := range []struct {
		name, source string
		deps         map[string]string
		want         []string
	}{
		{"unrelated basename", `import "missing.proto";`,
			map[string]string{"other/missing.proto": ""}, []string{"missing protobuf import", "missing.proto"}},
		{"missing nested", `import "child.proto";`,
			map[string]string{"api/child.proto": "\nimport weak 'lost.proto';"}, []string{"api/child.proto:2:", "lost.proto"}},
		{"ambiguous", `import "model/item.proto";`,
			map[string]string{"y/model/item.proto": "", "x/model/item.proto": ""}, []string{"ambiguous", `"x/model/item.proto" and "y/model/item.proto"`}},
		{"cycle", `import "child.proto";`,
			map[string]string{"api/child.proto": `import "main.proto";`}, []string{"cycle", main}},
		{"two physical files", `import "a/a.proto"; import "b/b.proto";`,
			map[string]string{"a/a.proto": `import "msg.proto";`, "b/b.proto": `import "msg.proto";`, "a/msg.proto": "", "b/msg.proto": ""},
			[]string{"ambiguous", "a/msg.proto", "b/msg.proto"}},
		{"two names", `import "api/item.proto"; import "item.proto";`,
			map[string]string{"api/item.proto": ""}, []string{"imported as both", "api/item.proto", "item.proto"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.deps[main] = tc.source
			p := newProtoImports(nil, tc.deps)
			imports, deps, err := p.resolve(main, tc.source)
			if err == nil || len(imports)+len(deps) != 0 {
				t.Fatalf("expected failure without partial dependencies; got %v, %v, %v", imports, deps, err)
			}
			for _, want := range append(tc.want, main+":1:") {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("expected %q in %v", want, err)
				}
			}
		})
	}
}

func TestProtoImportsExactWins(t *testing.T) {
	files := map[string]string{
		"item.proto":           "message A {}",
		"api/item.proto":       "message B {}",
		"other/api/item.proto": "message C {}",
	}
	p := newProtoImports(nil, files)
	imports, _, err := p.resolve("api/main.proto", `import "item.proto"; import "api/item.proto";`)
	if err != nil || imports["item.proto"] != files["item.proto"] || imports["api/item.proto"] != files["api/item.proto"] {
		t.Fatalf("expected exact repository paths, got %v, %v", imports, err)
	}
}

func TestProtoImportsHasService(t *testing.T) {
	p := newProtoImports(nil, nil)
	for _, tc := range []struct {
		source         string
		service, known bool
	}{
		{"// service Foo {}\nmessage Item {}", false, true},
		{"service Foo {}", true, true},
		{"message Bad {", false, false},
	} {
		if got, known := p.hasService("file.proto", tc.source); got != tc.service || known != tc.known {
			t.Errorf("%s: got service=%v, known=%v", tc.source, got, known)
		}
	}
}

func TestProtoImportsLimits(t *testing.T) {
	files := make(map[string]string)
	for i := 0; i < grpcengine.MaxBundleFiles; i++ {
		files[fmt.Sprintf("%d.proto", i)] = fmt.Sprintf("import '%d.proto';", i+1)
	}
	files[fmt.Sprintf("%d.proto", grpcengine.MaxBundleFiles)] = ""
	p := newProtoImports(nil, files)
	if _, _, err := p.resolve("0.proto", files["0.proto"]); err == nil || !strings.Contains(err.Error(), "files") {
		t.Fatalf("expected file limit, got %v", err)
	}
	source := strings.Repeat("import 'google/protobuf/timestamp.proto';", grpcengine.MaxBundleFiles+65)
	if _, _, err := p.resolve("0.proto", source); err == nil || !strings.Contains(err.Error(), "excessive") {
		t.Fatalf("expected import limit, got %v", err)
	}
	if _, _, err := p.resolve("0.proto", strings.Repeat(" ", grpcengine.MaxBundleBytes)); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Fatalf("expected byte limit, got %v", err)
	}
}
