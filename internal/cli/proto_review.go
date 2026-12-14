package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

type protoEdit struct {
	beforeName, afterName string
	before, after         string
	existed, exists       bool
}

// Git supplies exact baseline blobs for the changes. Unchanged tracked
// sources can be shared between revisions. Never substitute the working
// copy of an edited dependency into an older service.
func (r *reviewReport) reviewProtoEdits(ctx context.Context, root *os.Root, edits []protoEdit, reg *engine.Registry) error {
	if r.HeadCommit == "" {
		tracked, err := reviewGitCommand(ctx, root.Name(), "ls-files", "--cached", "-z", "--", "*.proto").Output()
		if err != nil {
			return err
		}
		return r.compareProto(root, root.FS(), strings.Split(string(tracked), "\x00"), edits, reg)
	}
	return withSelectedSnapshot(ctx, root.Name(), r.HeadCommit, func(name string) bool {
		return strings.HasSuffix(name, ".proto")
	}, func(tree fs.FS) error {
		var names []string
		err := fs.WalkDir(tree, ".", func(name string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				names = append(names, name)
			}
			return err
		})
		if err != nil {
			return err
		}
		return r.compareProto(root, tree, names, edits, reg)
	})
}

func (r *reviewReport) compareProto(root *os.Root, tree fs.FS, tracked []string, edits []protoEdit, reg *engine.Registry) error {
	changed := map[string]bool{}
	oldFiles, newFiles := map[string]string{}, map[string]string{}
	total := 0
	for _, e := range edits {
		changed[e.beforeName], changed[e.afterName] = true, true
		if e.existed {
			oldFiles[e.beforeName] = e.before
		}
		if e.exists {
			newFiles[e.afterName] = e.after
		}
		total += len(e.before) + len(e.after)
	}
	const budget = 64 << 20
	for _, path := range tracked {
		if path == "" || changed[path] {
			continue
		}
		info, err := fs.Lstat(tree, path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > budget-int64(total) || len(oldFiles) >= 4096 {
			return fmt.Errorf("protobuf review exceeds 4096 files or 64 MiB. Review a smaller directory")
		}
		f, err := tree.Open(path)
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(io.LimitReader(f, int64(budget-total+1)))
		f.Close()
		if readErr != nil {
			return readErr
		}
		total += len(data)
		text := string(data)
		oldFiles[path], newFiles[path] = text, text
	}
	if total > budget || len(oldFiles) > 4096 || len(newFiles) > 4096 {
		return fmt.Errorf("protobuf review exceeds 4096 files or 64 MiB. Review a smaller directory")
	}
	old := discovery.NewProtoProject(root, oldFiles)
	next := discovery.NewProtoProject(root, newFiles)
	affected := map[string]bool{}
	for _, project := range []*discovery.ProtoProject{old, next} {
		for _, path := range project.AffectedServices(changed) {
			affected[path] = true
		}
	}
	for _, path := range slices.Sorted(maps.Keys(affected)) {
		edits = append(edits, protoEdit{beforeName: path, afterName: path, existed: true, exists: true})
	}
	for _, e := range edits {
		var before, after string
		var err error
		// Deleted files are breaking independently of their old imports.
		if e.existed && e.exists {
			before, _, err = old.Bundle(e.beforeName)
			if err != nil {
				err = fmt.Errorf("baseline: %w", err)
			}
		}
		if err == nil && e.exists {
			after, _, err = next.Bundle(e.afterName)
		}
		file := reviewFile{Path: e.afterName, beforeName: e.beforeName}
		if err == nil {
			file.Diff, err = reviewSpec(reg, domain.ProtocolGRPC, before, after, e.existed, e.exists)
		}
		r.record(file, err)
	}
	return nil
}

func (r *reviewReport) record(file reviewFile, err error) {
	if err != nil {
		file.Error = err.Error()
		r.Invalid++
	} else {
		r.Breaking += file.Diff.BreakingCount
	}
	r.Files = append(r.Files, file)
}
