package localreview

import (
	"context"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/ashita-ai/tessera/internal/wire"
)

// Resolve only on a changed tagged wrapper. Keep the normal two-package
// comparison small, and never read an import path from the host filesystem.
func (scan *WireScan) stableImports(ctx context.Context, root *os.Root, base, head string, work fs.FS) wire.StableImport {
	type key struct{ dir, imported string }
	checked := map[key]*wire.StablePackage{}
	remaining := wirePackageLimit
	return func(ref wire.EmbeddedSource) *wire.StablePackage {
		k := key{path.Dir(ref.File), ref.Import}
		if seen, ok := checked[k]; ok {
			return seen
		}
		if len(checked) >= 8 || remaining <= 0 || ctx.Err() != nil {
			return nil
		}
		checked[k] = nil
		before, err := readImportedSnapshot(ctx, root.Name(), base, ref, &remaining)
		if err != nil {
			scan.retryRead = true
			return nil
		}
		if len(before) == 0 || remaining <= 0 {
			return nil
		}
		var after map[string][]byte
		if head == "" {
			after, err = readImportedPackage(work, ref, remaining)
			for _, data := range after {
				remaining -= len(data)
			}
		} else {
			after, err = readImportedSnapshot(ctx, root.Name(), head, ref, &remaining)
		}
		if err != nil {
			scan.retryRead = true
			return nil
		}
		checked[k] = wire.StableEmbeddings(before, after)
		return checked[k]
	}
}

func readImportedSnapshot(ctx context.Context, root, commit string, ref wire.EmbeddedSource, remaining *int) (map[string][]byte, error) {
	// Select plausible directories and module boundaries before fetching
	// blobs. Resolve the actual package using the revision's go.mod.
	leaf := path.Base(ref.Import)
	blobs, err := snapshotBlobs(ctx, root, commit, func(name string) bool {
		return path.Base(name) == "go.mod" ||
			path.Base(path.Dir(name)) == leaf && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
	})
	if err != nil {
		return nil, err
	}
	budget := *remaining
	for _, blob := range blobs {
		*remaining -= int(blob.size)
		if *remaining < 0 {
			return nil, nil
		}
	}
	var files map[string][]byte
	err = visitSnapshot(ctx, root, blobs, func(tree fs.FS) error {
		var err error
		files, err = readImportedPackage(tree, ref, budget)
		return err
	})
	return files, err
}

func readImportedPackage(tree fs.FS, ref wire.EmbeddedSource, budget int) (map[string][]byte, error) {
	dir := embeddedDirectory(tree, &ref)
	if dir == "" || path.Base(dir) != path.Base(ref.Import) {
		return nil, nil
	}
	// The ordinary wire scanner skips generated Protobuf code.
	// Don't infer the absence of codecs in an incomplete package.
	entries, err := fs.ReadDir(tree, dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".pb.go") {
			return nil, nil
		}
	}
	return readWirePackageLimit(tree, dir, budget)
}
