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
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	reviewSnapshotFiles = 100_000
	reviewSnapshotBytes = 512 << 20
)

var errSnapshotBytes = fmt.Errorf("review snapshot exceeds %d MiB", reviewSnapshotBytes>>20)

var reviewObjectID = regexp.MustCompile(`^(?:[a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)

type reviewBlob struct {
	name, oid string
	size      int64
}

// Store the base tree in one private, uncompressed archive. zip.Reader
// implements fs.FS, so scanning a large revision needs neither a checkout
// nor one create/unlink per file. Read Git blobs directly to avoid checkout
// filters, replacement refs and export-ignore/export-subst attributes.
func WithSnapshot(ctx context.Context, dir, commit string, visit func(fs.FS) error) error {
	return withSelectedSnapshot(ctx, dir, commit, nil, visit)
}

// DiscoverySnapshot is for repository discovery only. If media and archives
// push the full revision over the byte budget, retry selection before opening
// a single blob. Keep the same size, entry, path and collision limits.
func DiscoverySnapshot(ctx context.Context, dir, commit string, visit func(fs.FS) error) error {
	visited := false
	err := WithSnapshot(ctx, dir, commit, func(tree fs.FS) error { visited = true; return visit(tree) })
	if visited || !errors.Is(err, errSnapshotBytes) {
		return err
	}
	return withSelectedSnapshot(ctx, dir, commit, discoveryInput, visit)
}

func discoveryInput(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".mp4", ".mov", ".gz", ".zip", ".jar", ".tar", ".xz", ".zst", ".pdf", ".woff", ".woff2":
		return false
	}
	return true
}

// Select paths before requesting any blob. A source-only review should work
// when unrelated binary assets exceed the archive budget.
func withSelectedSnapshot(ctx context.Context, dir, commit string, include func(string) bool, visit func(fs.FS) error) error {
	blobs, err := snapshotBlobs(ctx, dir, commit, include)
	if err != nil {
		return err
	}
	return visitSnapshot(ctx, dir, blobs, visit)
}

func snapshotBlobs(ctx context.Context, dir, commit string, include func(string) bool) ([]reviewBlob, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	commit = strings.TrimSpace(commit)
	if !reviewObjectID.MatchString(commit) {
		return nil, errors.New("offline review requires a full Git commit hash")
	}
	var blobs []reviewBlob
	err := snapshotGit(ctx, dir, []string{"ls-tree", "-rlz", commit, "--", "."}, nil, func(r *bufio.Reader) error {
		var err error
		blobs, err = readSelectedTree(r, include)
		return err
	})
	if err != nil {
		return nil, err
	}
	return blobs, nil
}

func visitSnapshot(ctx context.Context, dir string, blobs []reviewBlob, visit func(fs.FS) error) (err error) {
	snapshot, err := os.CreateTemp("", "tessera-review-*.zip")
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, snapshot.Close(), os.Remove(snapshot.Name()))
	}()
	archive := zip.NewWriter(snapshot)
	if len(blobs) > 0 {
		var ids strings.Builder
		for _, b := range blobs {
			ids.WriteString(b.oid)
			ids.WriteByte('\n')
		}
		err = snapshotGit(ctx, dir, []string{"cat-file", "--batch"}, strings.NewReader(ids.String()), func(r *bufio.Reader) error {
			buf := make([]byte, 32<<10)
			for _, b := range blobs {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := b.write(archive, r, buf); err != nil {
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
	if err := archive.Close(); err != nil {
		return err
	}
	info, err := snapshot.Stat()
	if err != nil {
		return err
	}
	tree, err := zip.NewReader(snapshot, info.Size())
	if err != nil {
		return err
	}
	if err := visit(tree); err != nil {
		return err
	}
	return ctx.Err()
}

// Read the NUL-delimited listing relative to the requested directory. Validate
// all sizes before writing blobs. Track directory spelling as well as filenames
// so that two separate Git directories cannot merge on a case-insensitive disk.
func readSelectedTree(r *bufio.Reader, include func(string) bool) ([]reviewBlob, error) {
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
		if include != nil && !include(name) {
			continue
		}
		size, err := strconv.ParseInt(parts[3], 10, 64)
		if parts[1] != "blob" || parts[0] != "100644" && parts[0] != "100755" || !reviewObjectID.MatchString(parts[2]) || err != nil || size < 0 {
			return nil, fmt.Errorf("invalid or unavailable Git blob %q. Check that the repository is complete locally", name)
		}
		if size > remaining {
			return nil, errSnapshotBytes
		}
		remaining -= size
		_, err = filepath.Localize(name)
		if err != nil || name == "." || strings.ContainsAny(name, "\\:") {
			return nil, fmt.Errorf("unsafe Git path %q", name)
		}
		for rel := name; rel != "."; rel = path.Dir(rel) {
			if strings.EqualFold(strings.TrimRight(path.Base(rel), " ."), ".git") {
				return nil, fmt.Errorf("unsafe Git metadata path %q", name)
			}
			folded := strings.ToLower(rel)
			if prev, ok := seen[folded]; ok {
				if prev.name != rel || !prev.dir || rel == name {
					return nil, fmt.Errorf("colliding Git paths %q and %q", prev.name, rel)
				}
				break
			}
			if rel != name {
				metadata -= len(rel)
			}
			if metadata < 0 || len(seen) >= 2*reviewSnapshotFiles {
				return nil, errors.New("review snapshot exceeds path metadata limit")
			}
			seen[folded] = entry{rel, rel != name}
		}
		blobs = append(blobs, reviewBlob{name, parts[2], size})
	}
}

func (b reviewBlob) write(archive *zip.Writer, r *bufio.Reader, buf []byte) error {
	header, err := r.ReadSlice('\n')
	if err != nil || string(header) != fmt.Sprintf("%s blob %d\n", b.oid, b.size) {
		return errors.New("Git blob is missing or inconsistent. Check that the repository is complete locally")
	}
	entry := zip.FileHeader{Name: b.name, Method: zip.Store}
	entry.SetMode(0600)
	file, err := archive.CreateHeader(&entry)
	if err != nil {
		return err
	}
	if n, err := io.CopyBuffer(file, io.LimitReader(r, b.size), buf); err != nil {
		return err
	} else if n != b.size {
		return io.ErrUnexpectedEOF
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
