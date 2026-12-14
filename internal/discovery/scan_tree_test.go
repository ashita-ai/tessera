package discovery

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

type countedTree struct {
	fstest.MapFS
	reads map[string]int
}

func (c countedTree) ReadDir(name string) ([]fs.DirEntry, error) {
	c.reads[name]++
	return fs.ReadDir(c.MapFS, name)
}

func TestScanTreeReusesListingsOnlyDuringOneScan(t *testing.T) {
	src := countedTree{fstest.MapFS{
		"services/shop/server.py":      {Data: []byte("before")},
		"services/shop/pyproject.toml": {},
	}, map[string]int{}}
	for n := 1; n <= 2; n++ {
		if _, err := AutoDetectFS(t.TempDir(), src, AutoDetectOptions{}); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{".", "services", "services/shop"} {
			if src.reads[p] != n {
				t.Errorf("scan %d: read %s %d times", n, p, src.reads[p])
			}
		}
	}
	tree := newScanTree(src)
	first, err := tree.ReadDir("services/shop")
	if err != nil || len(first) != 2 {
		t.Fatal(err)
	}
	first[0] = nil
	src.MapFS["services/shop/server.py"].Data = []byte("edited")
	second, err := tree.ReadDir("services/shop")
	if err != nil || len(second) != 2 || second[0] == nil {
		t.Fatal("cache shared a mutable slice", err)
	}
	data, err := fs.ReadFile(tree, "services/shop/server.py")
	if err != nil || string(data) != "edited" {
		t.Fatalf("file contents were cached: %q %v", data, err)
	}
}

func TestScanTreeBypassesOversizedAndFailedListings(t *testing.T) {
	src := countedTree{fstest.MapFS{"a/1": {}, "a/2": {}}, map[string]int{}}
	tree := newScanTree(src)
	tree.remaining = 2
	for range 2 {
		if entries, err := tree.ReadDir("a"); err != nil || len(entries) != 2 {
			t.Fatalf("truncated listing %v %v", entries, err)
		}
	}
	if src.reads["a"] != 2 {
		t.Fatal("oversized directory was cached")
	}
	if _, err := tree.ReadDir("b"); err == nil {
		t.Fatal("expected missing directory")
	}
	src.MapFS["b/3"] = &fstest.MapFile{}
	for range 2 {
		if _, err := tree.ReadDir("b"); err != nil {
			t.Fatal(err)
		}
	}
	if src.reads["b"] != 2 || tree.remaining != 0 {
		t.Fatal(src.reads, tree.remaining)
	}
}

func TestLocalTreeReusesOneConfinedParent(t *testing.T) {
	base := t.TempDir()
	rootDir := filepath.Join(base, "project")
	for _, file := range []string{"first/a", "first/b", "second/a", "../outside"} {
		target := filepath.Join(rootDir, file)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	local := &localTree{FS: root.FS(), root: root}
	defer local.close()
	tree := newScanTree(local)
	read := func(path, want string) {
		t.Helper()
		got, err := fs.ReadFile(tree, path)
		if err != nil || string(got) != want {
			t.Fatalf("%s returned %q, %v", path, got, err)
		}
	}
	read("first/a", "first/a")
	first := local.parent
	read("first/b", "first/b")
	if first == nil || first != local.parent {
		t.Fatal("siblings reopened the parent")
	}
	read("second/a", "second/a")
	if _, err := first.Stat("."); err == nil {
		t.Fatal("previous directory is still open")
	}
	for _, path := range []string{"first/../outside", "../outside", "first//a", "second/./a", "/second/a"} {
		if _, err := fs.ReadFile(tree, path); err == nil {
			t.Fatalf("opened invalid path %q", path)
		}
	}
	if err := os.Symlink("../first/a", filepath.Join(rootDir, "second", "inside")); err == nil {
		read("second/inside", "first/a")
		if err := os.Symlink("../../outside", filepath.Join(rootDir, "second", "escape")); err != nil {
			t.Fatal(err)
		}
		if _, err := fs.ReadFile(tree, "second/escape"); err == nil {
			t.Fatal("opened link outside checkout")
		}
	}
	last := local.parent
	local.close()
	if _, err := last.Stat("."); err == nil {
		t.Fatal("last directory is still open")
	}
	if _, err := root.Stat("."); err != nil {
		t.Fatal("closed borrowed root")
	}
}
