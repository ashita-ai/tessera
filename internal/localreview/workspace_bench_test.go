package localreview

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/mcp"
)

// Each request must locate its own caller even after sampling sites for
// one popular operation. Include directory changes and sibling reads.
func benchmarkWorkspace(b *testing.B) (*Project, []string) {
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
	b.Cleanup(func() { workspace.Close() })
	return &Project{workspace: workspace}, files
}

func BenchmarkWorkspaceImpact(b *testing.B) {
	project, files := benchmarkWorkspace(b)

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

// Both variants ask about the same three callers. Check the highlighted
// location in every row so reusing one caller's answer cannot look faster.
func BenchmarkWorkspacePreflight(b *testing.B) {
	project, files := benchmarkWorkspace(b)
	req := mcp.PreflightRequest{Locations: []mcp.SourceLocation{{File: files[0], Line: 1}, {File: files[len(files)/2], Line: 1}, {File: files[len(files)-1], Line: 1}}}
	check := func(b *testing.B, i int, r *ImpactReport) {
		if r.Total != 1 || len(r.Results[0].Calls) == 0 || r.Results[0].Calls[0].Location != req.Locations[i].File+":1" {
			b.Fatalf("lost caller %d", i)
		}
	}
	b.Run("separate", func(b *testing.B) {
		for b.Loop() {
			for i, loc := range req.Locations {
				r, err := project.Check(b.Context(), mcp.PreflightRequest{File: loc.File, Line: loc.Line})
				if err != nil {
					b.Fatal(err)
				}
				check(b, i, r.Impact)
			}
		}
	})
	b.Run("batch", func(b *testing.B) {
		for b.Loop() {
			r, err := project.Check(b.Context(), req)
			if err != nil {
				b.Fatal(err)
			}
			if len(r.Locations) != len(req.Locations) {
				b.Fatal("missing locations")
			}
			for i := range r.Locations {
				check(b, i, &r.Locations[i].Impact)
			}
		}
	})
}
