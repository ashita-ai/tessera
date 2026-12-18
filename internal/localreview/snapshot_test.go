package localreview

import (
	"archive/zip"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"strings"
	"testing"
)

func TestReviewSnapshotPinnedSubtree(t *testing.T) {
	repo := t.TempDir()
	temp := t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, temp)
	}
	checkCleanup := func() {
		t.Helper()
		if files, err := os.ReadDir(temp); err != nil || len(files) != 0 {
			t.Fatalf("temporary files left: %v %v", files, err)
		}
	}
	git := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir, cmd.Stdin = repo, strings.NewReader(input)
		cmd.Env = append(cmd.Environ(), "GIT_ALLOW_PROTOCOL=", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "init", "-q")
	tree := func(entries string) string { return git(entries, "mktree", "-z") }
	blob := func(mode, name, content string) string {
		return mode + " blob " + git(content, "hash-object", "-w", "--stdin") + "\t" + name + "\x00"
	}
	empty := git("", "commit-tree", tree(""), "-m", "empty tree")
	binary := strings.Repeat("a\x00b\n", 64000)
	child := tree(blob("100755", "tool", binary))
	const attrs = "hidden.ts export-ignore\nsubst.txt export-subst\n"
	project := tree(blob("100644", ".gitattributes", attrs) +
		blob("100644", "hidden.ts", "tracked") +
		blob("100644", "subst.txt", "$Format:%H$") +
		blob("100644", "empty file", "") +
		blob("120000", "link", "../outside") +
		"160000 commit " + empty + "\tmodule\x00" +
		"040000 tree " + child + "\tdir with spaces\x00")
	base := tree("040000 tree " + project + "\tshop project\x00" + blob("100644", "outside", "outside"))
	commit := git("", "commit-tree", base, "-m", "original")
	// Make the current index, replacement commit and working copy all disagree.
	git("", "read-tree", empty)
	git("", "replace", commit, empty)
	index := filepath.Join(repo, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "shop project")
	if err := os.MkdirAll(filepath.Join(sub, "new"), 0700); err != nil {
		t.Fatal(err)
	}
	changed := filepath.Join(sub, "hidden.ts")
	if err := os.WriteFile(changed, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("contract source", func(t *testing.T) {
		got, _, err := ContractAt(t.Context(), sub, commit, "hidden.ts", "openapi")
		if err != nil || got != "tracked" {
			t.Fatalf("wrong source %q: %v", got, err)
		}
		for _, path := range []string{"link", "module", "dir with spaces", "../outside", "hidden.ts/../link"} {
			if _, _, err := ContractAt(t.Context(), sub, commit, path, "openapi"); err == nil {
				t.Fatalf("accepted non-file %q", path)
			}
		}
		checkCleanup()
	})
	for _, dir := range []string{repo, sub, filepath.Join(sub, "new")} {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			seen := false
			err := WithSnapshot(t.Context(), dir, commit+"\n", func(root fs.FS) error {
				seen = true
				want := map[string]string{}
				if dir == repo || dir == sub {
					prefix := ""
					if dir == repo {
						prefix = "shop project/"
						want["outside"] = "outside"
					}
					want[prefix+".gitattributes"] = attrs
					want[prefix+"hidden.ts"] = "tracked"
					want[prefix+"subst.txt"] = "$Format:%H$"
					want[prefix+"empty file"] = ""
					want[prefix+"dir with spaces/tool"] = binary
				}
				err := fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					info, err := d.Info()
					if err != nil {
						return err
					}
					if !d.IsDir() && info.Mode().Perm() != 0600 {
						t.Fatalf("unsafe permissions %s for %q", info.Mode(), name)
					}
					if d.IsDir() {
						return nil
					}
					rel := name
					expected, ok := want[rel]
					if !ok || !d.Type().IsRegular() {
						t.Fatalf("unexpected snapshot entry %q", rel)
					}
					got, err := fs.ReadFile(root, name)
					if err != nil || string(got) != expected {
						t.Fatalf("wrong contents in %q: %v", rel, err)
					}
					delete(want, rel)
					return nil
				})
				if len(want) != 0 {
					t.Fatal("missing tracked files")
				}
				return err
			})
			if err != nil || !seen {
				t.Fatalf("snapshot: %v", err)
			}
			checkCleanup()
		})
	}
	failed := errors.New("visit failed")
	err = WithSnapshot(t.Context(), sub, commit, func(fs.FS) error { return failed })
	if !errors.Is(err, failed) {
		t.Fatalf("lost visit error: %v", err)
	}
	checkCleanup()
	for _, invalid := range []string{"HEAD", "--help", strings.Repeat("0", len(commit))} {
		if err := WithSnapshot(t.Context(), sub, invalid, func(fs.FS) error { t.Fatal("visited an invalid base"); return nil }); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := WithSnapshot(ctx, sub, commit, func(fs.FS) error { t.Fatal("visited after cancellation"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
	if after, err := os.ReadFile(index); err != nil || string(after) != string(before) {
		t.Fatalf("modified index: %v", err)
	}
	if data, err := os.ReadFile(changed); err != nil || string(data) != "modified" {
		t.Fatalf("modified checkout: %v", err)
	}
}

func TestReviewSnapshotTreeValidation(t *testing.T) {
	id := strings.Repeat("a", 64)
	file := func(name string, size int) string { return fmt.Sprintf("100644 blob %s %8d\t%s\x00", id, size, name) }
	for _, tc := range []struct{ name, input, problem string }{
		{"exact byte limit", file("ok", reviewSnapshotBytes), ""},
		{"aggregate bytes", file("a", reviewSnapshotBytes) + file("b", 1), "512 MiB"},
		{"entry count", strings.Repeat("120000 blob "+id+" 1\tlink\x00", reviewSnapshotFiles+1), "100000"},
		{"negative size", file("invalid", -1), "invalid"},
		{"absolute", file("/escape", 0), "unsafe"},
		{"escape", file("parent/../escape", 0), "unsafe"},
		{"backslash", file("a\\b", 0), "unsafe"},
		{"drive path", file("C:/outside", 0), "unsafe"},
		{"Git metadata", file("nested/.GiT/config", 0), "unsafe"},
		{"case collision", file("Src/a", 0) + file("src/b", 0), "colliding"},
		{"file collision", file("a", 0) + file("A", 0), "colliding"},
		{"file used as directory", file("a", 0) + file("a/b", 0), "colliding"},
		{"duplicate", file("a", 0) + file("a", 0), "colliding"},
		{"truncated", strings.TrimSuffix(file("ok", 0), "\x00"), "truncated"},
		{"malformed", "100644 blob nope\tbroken\x00", "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blobs, err := readSelectedTree(bufio.NewReader(strings.NewReader(tc.input)), nil)
			if tc.problem == "" {
				if err != nil || len(blobs) != 1 || blobs[0].size != reviewSnapshotBytes {
					t.Fatalf("valid listing: %+v, %v", blobs, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.problem) {
				t.Fatalf("expected %q, got %v", tc.problem, err)
			}
		})
	}
}

func TestReviewSnapshotInvalidBatch(t *testing.T) {
	b := reviewBlob{"a", strings.Repeat("b", 40), 3}
	header := b.oid + " blob 3\n"
	for _, data := range []string{b.oid + " missing\n", b.oid + " blob 4\ntext\n", header + "a", header + "abc!", strings.Repeat("f", 40) + " blob 3\nabc\n"} {
		err := b.write(zip.NewWriter(io.Discard), bufio.NewReader(strings.NewReader(data)), make([]byte, 2))
		if err == nil {
			t.Fatalf("accepted corrupt batch %q", data)
		}
	}
}
