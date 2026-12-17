package discovery

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
)

// A scan visits directories for contracts, project markers and then source
// analysis. Share the sorted listings between those passes, never between
// scans. File opens and metadata checks still use the original filesystem.
type scanTree struct {
	fs.FS
	dirs      map[string][]fs.DirEntry
	remaining int
}

func newScanTree(root fs.FS) *scanTree {
	return &scanTree{FS: root, dirs: make(map[string][]fs.DirEntry), remaining: 100_000}
}

func (t *scanTree) Stat(name string) (fs.FileInfo, error) {
	return fs.Stat(t.FS, name)
}

func (t *scanTree) ReadDir(name string) ([]fs.DirEntry, error) {
	if entries, ok := t.dirs[name]; ok {
		return slices.Clone(entries), nil
	}
	// Cargo can create thousands of generated files under target. Only
	// prune a marked cache below a Cargo manifest. Preserve source trees
	// that happen to be named target and explicit file lookups.
	if path.Base(name) == "target" && t.cargoCache(name) {
		return nil, nil
	}
	entries, err := fs.ReadDir(t.FS, name)
	// Charge even empty directories. Beyond the limit fall back to walking the
	// original tree without limiting the project's discovery coverage.
	if err == nil && len(entries) < t.remaining {
		t.dirs[name] = slices.Clone(entries)
		t.remaining -= 1 + len(entries)
	}
	return entries, err
}

func (t *scanTree) cargoCache(name string) bool {
	if info, err := fs.Stat(t.FS, path.Join(path.Dir(name), "Cargo.toml")); err != nil || !info.Mode().IsRegular() {
		return false
	}
	tag := path.Join(name, "CACHEDIR.TAG")
	if !pythonSourceFile(t.FS, tag) {
		return false
	}
	data, ok := readCandidate(t.FS, tag, 4096)
	return ok && bytes.HasPrefix(data, []byte("Signature: 8a477f597d28d172789f06886806bc55\n"))
}

// Local source files usually come in groups of siblings. Retain at most
// one directory handle so a run of siblings pays for one path traversal.
// The cursor belongs to one sequential scan. The project root retains
// responsibility for symlink resolution outside the current directory.
type localTree struct {
	fs.FS
	root   *os.Root
	dir    string
	parent *os.Root
}

func (t *localTree) close() {
	if t.parent != nil {
		_ = t.parent.Close()
		t.parent = nil
	}
}

func (t *localTree) ReadDir(name string) ([]fs.DirEntry, error) {
	return fs.ReadDir(t.FS, name)
}

func (t *localTree) Stat(name string) (fs.FileInfo, error) {
	return fs.Stat(t.FS, name)
}

func (t *localTree) Open(name string) (fs.File, error) {
	dir := path.Dir(name)
	if _, err := filepath.Localize(name); err != nil || dir == "." {
		return t.FS.Open(name)
	}
	if t.dir != dir {
		t.close()
		t.dir = dir
		t.parent, _ = t.root.OpenRoot(dir)
	}
	if t.parent != nil {
		if f, err := t.parent.FS().Open(path.Base(name)); err == nil {
			return f, nil
		}
	}
	// Explicit references can legitimately link to a sibling directory
	// within the checkout. Keep the original root's symlink rules and errors.
	return t.FS.Open(name)
}
