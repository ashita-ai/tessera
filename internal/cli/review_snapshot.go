package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	reviewSnapshotFiles = 100_000
	reviewSnapshotBytes = 512 << 20
)

var reviewObjectID = regexp.MustCompile(`^(?:[a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)

type reviewBlob struct {
	name, oid string
	size      int64
}

// withReviewSnapshot visits the pinned Git subtree without checkout filters,
// archive attributes, symlinks or submodules. Keep the directory basename
// because discovery uses it as a fallback service name.
func withReviewSnapshot(ctx context.Context, dir, commit string, visit func(root string) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	commit = strings.TrimSpace(commit)
	if !reviewObjectID.MatchString(commit) {
		return errors.New("offline review requires a full Git commit hash")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	base := filepath.Base(abs)
	if !filepath.IsLocal(base) || base == "." || strings.EqualFold(base, ".git") {
		return errors.New("offline review requires a named project directory")
	}
	tmp, err := os.MkdirTemp("", "tessera-review-*")
	if err != nil {
		return err
	}
	defer func() {
		if cleanup := os.RemoveAll(tmp); cleanup != nil {
			err = errors.Join(err, fmt.Errorf("clean up review snapshot: %w", cleanup))
		}
	}()
	project := filepath.Join(tmp, base)
	if err := os.Mkdir(project, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return err
	}
	defer root.Close()

	var blobs []reviewBlob
	err = snapshotGit(ctx, abs, []string{"ls-tree", "-rlz", commit, "--", "."}, nil, func(r *bufio.Reader) error {
		var err error
		blobs, err = readReviewTree(root, r)
		return err
	})
	if err != nil {
		return err
	}
	if len(blobs) > 0 {
		var ids strings.Builder
		for _, b := range blobs {
			ids.WriteString(b.oid)
			ids.WriteByte('\n')
		}
		err = snapshotGit(ctx, abs, []string{"cat-file", "--batch"}, strings.NewReader(ids.String()), func(r *bufio.Reader) error {
			for _, b := range blobs {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := b.write(root, r); err != nil {
					return fmt.Errorf("read %q: %w", b.name, err)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := visit(project); err != nil {
		return err
	}
	return ctx.Err()
}

// Read the NUL-delimited listing relative to the requested directory. Validate
// all sizes before writing blobs. Track directory spelling as well as filenames
// so that two separate Git directories cannot merge on a case-insensitive disk.
func readReviewTree(root *os.Root, r *bufio.Reader) ([]reviewBlob, error) {
	type entry struct {
		name string
		dir  bool
	}
	var blobs []reviewBlob
	seen := map[string]entry{}
	remaining, metadata := int64(reviewSnapshotBytes), 64<<20
	for n := 0; ; n++ {
		line, err := r.ReadSlice(0)
		if err == io.EOF && len(line) == 0 {
			return blobs, nil
		}
		if err != nil {
			return nil, errors.New("truncated or oversized Git tree entry")
		}
		if n >= reviewSnapshotFiles {
			return nil, fmt.Errorf("review snapshot exceeds %d Git entries", reviewSnapshotFiles)
		}
		metadata -= len(line)
		if metadata < 0 {
			return nil, errors.New("review snapshot exceeds 64 MiB of path metadata")
		}
		header, name, ok := strings.Cut(string(line[:len(line)-1]), "\t")
		parts := strings.Fields(header)
		if !ok || len(parts) != 4 {
			return nil, errors.New("invalid Git tree entry")
		}
		if parts[0] == "120000" || parts[0] == "160000" {
			continue
		}
		size, err := strconv.ParseInt(parts[3], 10, 64)
		if parts[1] != "blob" || parts[0] != "100644" && parts[0] != "100755" || !reviewObjectID.MatchString(parts[2]) || err != nil || size < 0 {
			return nil, fmt.Errorf("invalid or unavailable Git blob %q. Check that the repository is complete locally", name)
		}
		if size > remaining {
			return nil, fmt.Errorf("review snapshot exceeds %d MiB", reviewSnapshotBytes>>20)
		}
		remaining -= size
		local, err := filepath.Localize(name)
		if err != nil || name == "." || strings.ContainsAny(name, "\\:") {
			return nil, fmt.Errorf("unsafe Git path %q", name)
		}
		var dirs []string
		for rel := local; rel != "."; rel = filepath.Dir(rel) {
			if strings.EqualFold(strings.TrimRight(filepath.Base(rel), " ."), ".git") {
				return nil, fmt.Errorf("unsafe Git metadata path %q", name)
			}
			folded := strings.ToLower(rel)
			if prev, ok := seen[folded]; ok {
				if prev.name != rel || !prev.dir || rel == local {
					return nil, fmt.Errorf("colliding Git paths %q and %q", prev.name, rel)
				}
				break
			}
			if rel != local {
				dirs = append(dirs, rel)
				metadata -= len(rel)
			}
			if metadata < 0 || len(seen) >= 2*reviewSnapshotFiles {
				return nil, errors.New("review snapshot exceeds path metadata limit")
			}
			seen[folded] = entry{rel, rel != local}
		}
		for _, dir := range slices.Backward(dirs) {
			if err := root.Mkdir(dir, 0700); err != nil {
				return nil, fmt.Errorf("create snapshot directory %q: %w", dir, err)
			}
		}
		blobs = append(blobs, reviewBlob{local, parts[2], size})
	}
}

func (b reviewBlob) write(root *os.Root, r *bufio.Reader) error {
	header, err := r.ReadSlice('\n')
	if err != nil || string(header) != fmt.Sprintf("%s blob %d\n", b.oid, b.size) {
		return errors.New("Git blob is missing or inconsistent. Check that the repository is complete locally")
	}
	file, err := root.OpenFile(b.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.CopyN(file, r, b.size)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return err
	}
	if delim, err := r.ReadByte(); err != nil || delim != '\n' {
		return errors.New("invalid Git blob terminator")
	}
	return nil
}

func reviewGitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// Partial clones must fail locally instead of contacting a promisor remote.
	cmd.Env = append(cmd.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_NO_REPLACE_OBJECTS=1", "GIT_OPTIONAL_LOCKS=0")
	return cmd
}

func snapshotGit(ctx context.Context, dir string, args []string, input io.Reader, read func(*bufio.Reader) error) error {
	cmd := reviewGitCommand(ctx, dir, args...)
	cmd.Stdin = input
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	r := bufio.NewReaderSize(out, 16<<10)
	readErr := read(r)
	if readErr == nil {
		if _, err := r.Peek(1); err != io.EOF {
			readErr = errors.New("unexpected trailing Git output")
		}
	}
	if readErr != nil {
		// A limit or disk error can leave both sides of the batch pipe blocked.
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	if readErr != nil {
		return fmt.Errorf("git %s: %w", args[0], readErr)
	}
	if waitErr != nil {
		return fmt.Errorf("git %s failed. Check that the commit and its objects are available locally: %w", args[0], waitErr)
	}
	return nil
}
