package localreview

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

// Git diff can report a clean tree even after tracked files change when
// the index asks Git to skip their contents. Check before the no-edits
// shortcut as well as when unrelated files have visible modifications.
func checkFreezeIndex(ctx context.Context, dir string) error {
	return snapshotGit(ctx, dir, []string{"ls-files", "-v", "-z", "--", "."}, nil, func(r *bufio.Reader) error {
		remaining := 64 << 20
		for n := 0; ; n++ {
			line, err := r.ReadSlice(0)
			if err == io.EOF && len(line) == 0 {
				return nil
			}
			if err != nil || len(line) < 4 || line[1] != ' ' {
				return fmt.Errorf("invalid Git index entry")
			}
			remaining -= len(line)
			if n >= reviewSnapshotFiles || remaining < 0 {
				return fmt.Errorf("Git index exceeds the route review limit. Check a smaller directory")
			}
			switch line[0] {
			case 'H':
				// Tracked and visible to Git.
			case 'S', 's':
				return fmt.Errorf("Git marks %q as skip-worktree. Check a complete working tree or compare commits with --head", line[2:len(line)-1])
			case 'h':
				return fmt.Errorf("Git marks %q as assume-unchanged. Check a complete working tree or compare commits with --head", line[2:len(line)-1])
			default:
				return fmt.Errorf("resolve Git index conflicts before checking the working tree")
			}
		}
	})
}

// Restrict source analysis to files in the index. The actual bytes come from
// the working tree so unstaged edits and deletions are part of the review.
// ReadDir filters the listing as well as Open. In particular an untracked
// replacement handler cannot hide a deletion from a branch review.
type trackedSource struct {
	files fs.FS
	names map[string]bool
}

func (s trackedSource) Open(name string) (fs.File, error) {
	if !s.names[name] {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	// An indexed regular file may have been replaced by a link or FIFO.
	info, err := fs.Lstat(s.files, name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return s.files.Open(name)
}

func (s trackedSource) ReadDir(name string) ([]fs.DirEntry, error) {
	if !s.names[name] {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	all, err := fs.ReadDir(s.files, name)
	if err != nil {
		return nil, err
	}
	entries := all[:0]
	for _, e := range all {
		if s.names[path.Join(name, e.Name())] && e.Type()&fs.ModeSymlink == 0 {
			entries = append(entries, e)
		}
	}
	return entries, nil
}

func trackedReviewSource(ctx context.Context, root *os.Root) (*trackedSource, error) {
	source := trackedSource{files: root.FS(), names: map[string]bool{".": true}}
	err := snapshotGit(ctx, root.Name(), []string{"ls-files", "--stage", "-t", "-z", "--", "."}, nil, func(r *bufio.Reader) error {
		remaining := 64 << 20
		for n := 0; ; n++ {
			line, err := r.ReadSlice(0)
			if err == io.EOF && len(line) == 0 {
				return nil
			}
			if err != nil {
				return fmt.Errorf("truncated or oversized Git index entry")
			}
			remaining -= len(line)
			head, name, ok := strings.Cut(string(line[:len(line)-1]), "\t")
			parts := strings.Fields(head)
			if !ok || len(parts) != 4 || !fs.ValidPath(name) || name == "." {
				return fmt.Errorf("invalid Git index entry")
			}
			if n >= reviewSnapshotFiles || remaining < 0 {
				return fmt.Errorf("Git index exceeds the route review limit. Check a smaller directory")
			}
			if parts[3] != "0" {
				return fmt.Errorf("resolve Git conflicts in %q and check again", name)
			}
			if parts[1] != "100644" && parts[1] != "100755" {
				continue
			}
			if parts[0] == "S" {
				return fmt.Errorf("Git marks %q as skip-worktree. Compare routes in a fully checked out directory", name)
			}
			for p := name; !source.names[p]; p = path.Dir(p) {
				if p != name {
					remaining -= len(p)
				}
				if remaining < 0 || len(source.names) > 2*reviewSnapshotFiles {
					return fmt.Errorf("Git index exceeds the route review limit. Check a smaller directory")
				}
				source.names[p] = true
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return &source, nil
}
