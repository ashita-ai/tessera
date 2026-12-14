package discovery

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadCandidateLimits(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "repo")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"input.go", "../external.go"} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if b, ok := readCandidate(root.FS(), "input.go", 4); !ok || string(b) != "test" {
		t.Fatal("failed to read candidate at size limit")
	}
	if _, ok := readCandidate(root.FS(), "input.go", 3); ok {
		t.Fatal("read candidate past size limit")
	}
	for _, name := range []string{".", "missing.go", "../external.go"} {
		if _, ok := readCandidate(root.FS(), name, 100); ok {
			t.Errorf("unexpected read of %s", name)
		}
	}
	if err := os.Symlink("../external.go", filepath.Join(dir, "linked.go")); err == nil {
		if _, ok := readCandidate(root.FS(), "linked.go", 100); ok {
			t.Error("read a symlink target outside the checkout")
		}
	}
}
