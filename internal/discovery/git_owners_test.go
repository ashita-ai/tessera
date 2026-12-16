package discovery

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestGitOwnerLookupRetryBudget(t *testing.T) {
	dirs := map[string][]string{
		"api":   {"web", "worker"},
		"cache": {"cache"},
		"new":   {"new"},
	}
	calls := map[string]int{}
	owners := collectGitOwners(dirs, func(dir string) ([]string, error) {
		calls[dir]++
		if dir == "new" {
			return nil, nil
		}
		if calls[dir] == 1 {
			return []string{"partial"}, context.DeadlineExceeded
		}
		return []string{"Alex"}, nil
	})
	if !maps.Equal(calls, map[string]int{"api": 2, "cache": 1, "new": 1}) {
		t.Fatalf("unexpected lookups %v", calls)
	}
	if !slices.Equal(owners["api"], []string{"Alex"}) || len(owners["cache"]) != 0 || len(owners["new"]) != 0 {
		t.Fatalf("unexpected contributors %v", owners)
	}
}

func TestGitOwnerDirectoryIsLiteral(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	for _, item := range []struct{ dir, author string }{{"app[id]", "Ada"}, {"appi", "Grace"}} {
		dir := filepath.Join(root, item.dir)
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n"), 0644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GIT_AUTHOR_NAME", item.author)
		t.Setenv("GIT_AUTHOR_EMAIL", "author@example.org")
		t.Setenv("GIT_COMMITTER_NAME", item.author)
		t.Setenv("GIT_COMMITTER_EMAIL", "author@example.org")
		git("add", "-A")
		git("commit", "--no-gpg-sign", "-m", "Add "+item.dir)
	}
	got, err := inferGitOwners(root, "app[id]")
	if err != nil || !slices.Equal(got, []string{"Ada"}) {
		t.Fatalf("literal directory history = %v, err = %v", got, err)
	}
}

func TestGitOwnerNormalization(t *testing.T) {
	got := rankGitOwners([]string{
		"JaneDoe",
		"JaneDoe",
		"JaneDoe",
		"Jane Doe",
		"jane  doe",
		"Bob Smith",
		"Bob Smith",
		"bobsmith",
		"Alice",
	}, 3)
	want := []string{"Jane Doe", "Bob Smith", "Alice"}
	if !slices.Equal(got, want) {
		t.Fatalf("rankGitOwners = %v, want %v", got, want)
	}
}
