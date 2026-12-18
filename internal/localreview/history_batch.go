package localreview

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/wire"
)

// A history window usually revisits the same package many times. Ask Git
// for all first-parent diffs in one process, fetch each relevant blob once
// and undo edits in memory from newest to oldest. This is an optimization
// only. On unsupported paths, incomplete objects or size limits use the
// ordinary pairwise reviewer, which can still report partial coverage.
type historyBatch struct {
	cache    wire.ParseCache
	edits    map[string]gitEdits
	blobs    map[string][]byte
	packages map[string]map[string][]byte
}

var errHistoryBatch = errors.New("cannot batch this Git history")

func loadHistoryBatch(ctx context.Context, dir string, commits []HistoryEntry) (*historyBatch, error) {
	if len(commits) < 2 {
		return nil, nil
	}
	var pairs strings.Builder
	for i, c := range commits[1:] {
		fmt.Fprintln(&pairs, commits[i].Head, c.Head)
	}
	batch := &historyBatch{edits: map[string]gitEdits{}, blobs: map[string][]byte{}, packages: map[string]map[string][]byte{}}
	ids := map[string]bool{}
	args := []string{"diff-tree", "--stdin", "--always", "--relative", "-r", "--no-textconv", "--no-ext-diff", "-M", "--raw", "--no-abbrev", "-z", "--", "."}
	err := snapshotGit(ctx, dir, args, strings.NewReader(pairs.String()), func(r *bufio.Reader) error {
		const limit = 16 << 20
		data, err := io.ReadAll(io.LimitReader(r, limit+1))
		if err != nil || len(data) > limit {
			return errHistoryBatch
		}
		raw := string(data)
		for _, c := range commits[:len(commits)-1] {
			head, rest, ok := strings.Cut(raw, "\x00")
			if !ok || head != c.Head {
				return errHistoryBatch
			}
			edits, next, err := parseEdits(rest)
			if err != nil {
				return err
			}
			raw = next
			batch.edits[head] = edits
			for dir := range edits.goDirs() {
				batch.packages[dir] = map[string][]byte{}
			}
			for _, e := range edits {
				if !safeHistoryPath(e.oldName) || !safeHistoryPath(e.name) {
					return errHistoryBatch
				}
				if wireFile(e.oldName) || specExtension(e.oldName) {
					ids[e.before] = true
				}
				if wireFile(e.name) || specExtension(e.name) {
					ids[e.after] = true
				}
			}
		}
		if raw != "" {
			return errHistoryBatch
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var initial []reviewBlob
	if len(batch.packages) > 0 {
		err = snapshotGit(ctx, dir, []string{"ls-tree", "-rlz", commits[0].Head, "--", "."}, nil, func(r *bufio.Reader) error {
			var err error
			initial, err = readSelectedTree(r, func(name string) bool { return wireFile(name) && batch.packages[path.Dir(name)] != nil })
			return err
		})
		if err != nil {
			return nil, err
		}
		for _, file := range initial {
			ids[file.oid] = true
		}
	}
	delete(ids, "")
	if len(ids) > reviewSnapshotFiles {
		return nil, errHistoryBatch
	}
	if len(ids) > 0 {
		keys := slices.Sorted(maps.Keys(ids))
		err = readHistoryBlobs(ctx, dir, keys, func(id string, body []byte) { batch.blobs[id] = body })
		if err != nil {
			return nil, err
		}
	}
	for _, file := range initial {
		batch.packages[path.Dir(file.name)][file.name] = batch.blobs[file.oid]
	}
	return batch, nil
}

func safeHistoryPath(name string) bool {
	return fs.ValidPath(name) && name != "." && !strings.ContainsAny(name, "\\:")
}

func (b *historyBatch) compare(ctx context.Context, root *os.Root, e HistoryEntry) (*Report, error) {
	edits := b.edits[e.Head]
	result := &Report{BaseCommit: e.Base, HeadCommit: e.Head}
	dirs := edits.goDirs()
	if len(dirs) > 0 {
		after := map[string]map[string][]byte{}
		for dir := range dirs {
			after[dir] = maps.Clone(b.packages[dir])
		}
		// Remove all destinations first. A rename may also reuse a path that
		// was present on the other side of this same commit.
		for _, edit := range edits {
			if wireFile(edit.name) {
				delete(b.packages[path.Dir(edit.name)], edit.name)
			}
		}
		for _, edit := range edits {
			if edit.before != "" && wireFile(edit.oldName) {
				b.packages[path.Dir(edit.oldName)][edit.oldName] = b.blobs[edit.before]
			}
		}
		scan := newWireScan()
		stable := scan.stableImports(ctx, root, e.Base, e.Head, nil)
		var sites []WireSite
		for _, dir := range slices.Sorted(maps.Keys(dirs)) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			a, z := b.packages[dir], after[dir]
			sites = scan.comparePackage(ctx, &b.cache, stable, sites, dir, a, z, !packageFits(a) || !packageFits(z))
		}
		if len(sites) > 0 {
			scan.Groups = groupWireSites(sites)
		}
		result.WireScan = scan
	}
	err := result.reviewSpecs(ctx, root, edits, func(id string) (string, error) {
		data, ok := b.blobs[id]
		if !ok {
			return "", errHistoryBatch
		}
		return string(data), nil
	})
	return result, err
}

func packageFits(files map[string][]byte) bool {
	if len(files) > wirePackageFiles {
		return false
	}
	remaining := wirePackageLimit
	for _, data := range files {
		remaining -= len(data)
		if remaining < 0 || len(data) > wireFileLimit {
			return false
		}
	}
	return true
}

func readHistoryBlobs(ctx context.Context, dir string, keys []string, visit func(string, []byte)) error {
	return snapshotGit(ctx, dir, []string{"cat-file", "--batch"}, strings.NewReader(strings.Join(keys, "\n")+"\n"), func(r *bufio.Reader) error {
		remaining := int64(64 << 20)
		for _, id := range keys {
			header, err := r.ReadSlice('\n')
			if err != nil {
				return err
			}
			sizeText, ok := strings.CutPrefix(strings.TrimSuffix(string(header), "\n"), id+" blob ")
			size, err := strconv.ParseInt(sizeText, 10, 64)
			if !ok || err != nil || size < 0 || size > remaining {
				return errHistoryBatch
			}
			remaining -= size
			body := make([]byte, size)
			if _, err := io.ReadFull(r, body); err != nil {
				return err
			}
			if b, err := r.ReadByte(); err != nil || b != '\n' {
				return errHistoryBatch
			}
			visit(id, body)
		}
		return nil
	})
}
