package sourcefs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newSourceRoot(t *testing.T, marker string, paths ...string) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for _, path := range paths {
		full := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(marker+"/"+path), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	return root
}

func TestCursorChangesRootAndBranch(t *testing.T) {
	deep := strings.Repeat("d/", maxParents+4) + "code"
	paths := []string{"one/two/first", "one/two/second", "one/three/first", "top", deep, "one/two/first"}
	a, b := newSourceRoot(t, "a", paths...), newSourceRoot(t, "b", paths...)
	c := NewCursor(t.Context())
	defer c.Close()
	for _, tc := range []struct {
		marker string
		root   *os.Root
	}{{"a", a}, {"b", b}, {"a", a}} {
		for _, p := range paths {
			f, err := c.Open(tc.root, p)
			if err != nil {
				t.Fatalf("open %q: %v", p, err)
			}
			raw, err := io.ReadAll(f)
			if closeErr := f.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if err != nil || string(raw) != tc.marker+"/"+p {
				t.Fatalf("read %q: %s %v", p, raw, err)
			}
			if len(c.stack) > maxParents {
				t.Fatalf("retained %d directories", len(c.stack))
			}
		}
	}
	c.Close()
	if c.root != nil || len(c.stack) != 0 {
		t.Fatal("cursor retained directories after close")
	}
}

func TestCursorRejectsInvalidPathsAndHonorsCancellation(t *testing.T) {
	root := newSourceRoot(t, "a", "one/two/first", ".git/config")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := NewCursor(ctx)
	defer c.Close()
	for _, p := range []string{"", "../one", "/one", "one//two", "one/../two", ".git", ".git/config", "one/two/first/child"} {
		if f, err := c.Open(root, p); err == nil {
			f.Close()
			t.Errorf("accepted %q", p)
		}
	}
	if _, err := c.Open(root, "one/two/missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	cancel()
	if _, err := c.Open(root, "one/two/first"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCursorSkipsSymlinksInSharedPrefix(t *testing.T) {
	root := newSourceRoot(t, "a", "one/two/first")
	if err := os.Symlink("two", filepath.Join(root.Name(), "one", "link")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink("first", filepath.Join(root.Name(), "one", "two", "file")); err != nil {
		t.Fatal(err)
	}
	c := NewCursor(t.Context())
	defer c.Close()
	f, err := c.Open(root, "one/two/first")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	for _, p := range []string{"one/two/file", "one/link/first", "one/link"} {
		if f, err := c.Open(root, p); err == nil {
			f.Close()
			t.Errorf("accepted %q", p)
		}
	}
}
