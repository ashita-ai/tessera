package localreview

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// Each request must locate its own caller even after sampling sites for
// one popular operation. Include directory changes and sibling reads.
func BenchmarkWorkspaceImpact(b *testing.B) {
	root := filepath.Join(b.TempDir(), "storefront")
	if err := os.Mkdir(root, 0700); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"name":"storefront"}`), 0600); err != nil {
		b.Fatal(err)
	}
	var files []string
	for group := range 32 {
		dir := filepath.Join(root, "src", "app", "pages", fmt.Sprintf("category-%02d", group), "components")
		if err := os.MkdirAll(dir, 0700); err != nil {
			b.Fatal(err)
		}
		for page := range 8 {
			file := filepath.Join(dir, fmt.Sprintf("page-%d.ts", page))
			if err := os.WriteFile(file, []byte(`fetch("/books")`), 0600); err != nil {
				b.Fatal(err)
			}
			rel, err := filepath.Rel(filepath.Dir(root), file)
			if err != nil {
				b.Fatal(err)
			}
			files = append(files, filepath.ToSlash(rel))
		}
	}
	workspace, err := discovery.OpenWorkspace([]string{root, "../../testdata/specs/catalog.yaml"})
	if err != nil {
		b.Fatal(err)
	}
	defer workspace.Close()
	project := &Project{workspace: workspace}
	var i int
	for b.Loop() {
		file := files[i%len(files)]
		got, err := project.Impact(b.Context(), file, 1, 5, 0)
		if err != nil {
			b.Fatal(err)
		}
		r := got.(ImpactReport)
		if r.Total != 1 || r.Results[0].Operation != "GET /books" || len(r.Results[0].Calls) == 0 || r.Results[0].Calls[0].Location != file+":1" {
			b.Fatalf("lost caller %s", file)
		}
		i++
	}
}
