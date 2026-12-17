package localreview

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestContextUnverifiedMethods(t *testing.T) {
	f := rangeFixture{t, t.TempDir()}
	f.write("services/items/openapi.yaml", `openapi: 3.0.3
info: {title: Items, version: 1.0.0}
paths:
  /items:
    get:
      responses:
        "200": {$ref: "other.yaml#/components/responses/List"}
    delete:
      responses:
        "204": {description: removed}
`)
	p := &Project{dir: f.dir, sourceOnly: true}
	c := readContext(t, p, "GET /items", 5)
	if c.Coverage.InvalidSpecs != 1 || c.TotalMatches != 1 || c.Results[0].Source != "unverified_declaration" || c.Results[0].Declaration != "services/items/openapi.yaml:5" || c.Results[0].Registration != "" || c.Results[0].Call != "" {
		t.Fatalf("context %+v", c)
	}
	i, err := p.impactAt(t.Context(), "", "services/items/openapi.yaml", 5, 5, 0)
	if err != nil || i.Total != 1 || i.Results[0].Operation != "GET /items" || i.Results[0].Contract != "invalid" || i.Results[0].Watch != nil {
		t.Fatal(err, i)
	}
	traffic, err := p.Traffic(t.Context(), []mcp.TrafficRow{{Route: "GET /items", Status: 200, Count: 4}}, false)
	if err != nil || traffic.(TrafficReport).Matched != 0 {
		t.Fatal(err, traffic)
	}
}

func TestDiscoverySnapshotOverBudget(t *testing.T) {
	f := newRangeFixture(t)
	// Share one object across many paths to exercise the aggregate budget
	// without allocating a large file or copying it into a ZIP.
	f.write("base.png", strings.Repeat("x", 1<<20))
	f.write("src/main.go", "package service")
	f.save()
	oid := f.git("rev-parse", "HEAD:base.png")
	var entries strings.Builder
	for i := range 513 {
		fmt.Fprintf(&entries, "100644 blob %s\t%03d.PNG\n", oid, i)
	}
	dir := f.dir
	cmd := reviewGitCommand(t.Context(), dir, "mktree")
	cmd.Stdin = strings.NewReader(entries.String())
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	tree := strings.TrimSpace(string(raw))
	f.git("read-tree", "--prefix=media/", tree)
	rev := f.git("write-tree")
	calls := 0
	visit := func(tree fs.FS) error {
		calls++
		if _, err := fs.Stat(tree, "src/main.go"); err != nil {
			t.Fatal(err)
		}
		if _, err := fs.Stat(tree, "base.png"); err == nil {
			t.Fatal("media was not pruned")
		}
		return nil
	}
	if err := WithSnapshot(t.Context(), dir, rev, visit); err == nil || calls != 0 {
		t.Fatal(err, calls)
	}
	if err := DiscoverySnapshot(t.Context(), dir, rev, visit); err != nil || calls != 1 {
		t.Fatal(err, calls)
	}
	for _, name := range []string{"doc.json", "foo.go", "backend.java", "CACHEDIR.TAG", "spec.yaml", "a.png.ts", "Dockerfile"} {
		if !discoveryInput(name) {
			t.Fatal(name)
		}
	}
}
