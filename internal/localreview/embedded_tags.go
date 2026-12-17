package localreview

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path"

	"github.com/ashita-ai/tessera/internal/gosource"
	"github.com/ashita-ai/tessera/internal/wire"
)

// Look only inside the source file's own tracked Go module. A nested
// module, missing manifest or unresolved replacement leaves the gap alone.
func embeddedDirectory(tree fs.FS, ref *wire.EmbeddedSource) string {
	dir := path.Dir(ref.File)
	for depth := 0; depth < 32; depth++ {
		f, err := tree.Open(path.Join(dir, "go.mod"))
		if err == nil {
			defer f.Close()
			const limit = 1 << 20
			raw, err := io.ReadAll(io.LimitReader(f, limit+1))
			if err != nil || len(raw) > limit {
				return ""
			}
			modules := gosource.Modules{dir: gosource.ModuleAt(dir, string(raw))}
			target := modules.Resolve(ref.File, ref.Import)
			if target == "" || target == path.Dir(ref.File) {
				return ""
			}
			for d := target; d != dir; d = path.Dir(d) {
				if d == "." || depth >= 64 {
					return ""
				}
				if _, err := fs.Stat(tree, path.Join(d, "go.mod")); !errors.Is(err, fs.ErrNotExist) {
					return ""
				}
				depth++
			}
			return target
		}
		if dir == "." || !errors.Is(err, fs.ErrNotExist) {
			break
		}
		dir = path.Dir(dir)
	}
	return ""
}

func (scan *WireScan) linkEmbeddedTags(ctx context.Context, tree fs.FS) {
	if scan == nil {
		return
	}
	// Bound the extra work independently of how many types a source file
	// declares. Package reads use the same limits as the full comparison.
	remaining := wirePackageLimit
	lookups := 0
	for i := range scan.Issues {
		issue := &scan.Issues[i]
		if issue.Embedding == nil {
			continue
		}
		if ctx.Err() != nil || lookups >= 8 || remaining <= 0 {
			return
		}
		lookups++
		dir := embeddedDirectory(tree, issue.Embedding)
		if dir == "" {
			// A missing target and a failed module read are indistinguishable.
			scan.retryRead = true
			continue
		}
		files, err := readWirePackageLimit(tree, dir, remaining)
		if err != nil {
			scan.retryRead = true
			return
		}
		for _, data := range files {
			remaining -= len(data)
		}
		issue.LinkEmbeddedTags(files)
		for i, t := range issue.RemovedTags {
			if e := t.Embedded; e != nil && !safeContextHit(ContextHit{Producer: "local", Declaration: e.Declaration, Registration: e.Embedding, Handler: e.Symbol}) {
				issue.RemovedTags[i].Embedded = nil
			}
		}
	}
}
