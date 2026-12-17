package localreview

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// SharedComponentGap is file-level evidence. A reference to the changed
// fragment does not identify which component changed or establish a break.
type SharedComponentGap struct {
	Path      string `json:"path"`
	Contracts int    `json:"referring_contracts"`
	Example   string `json:"example_reference"`
	uses      map[string]map[string]openapi.ComponentUse
}

func (g SharedComponentGap) summary() string {
	noun := "contracts"
	if g.Contracts == 1 {
		noun = "contract"
	}
	return fmt.Sprintf("Cannot verify the changed OpenAPI fragment across %d unchanged %s. Check %s.", g.Contracts, noun, g.Example)
}

// Only inspect unchanged tracked documents in the edited directories.
// Changed contracts already have a full comparison. Never open a path
// supplied by a reference or mix working files into a pinned revision.
func (r *Report) sharedComponents(ctx context.Context, dir string, edits gitEdits, fragments map[string]bool) error {
	dirs, changed := map[string]bool{}, map[string]bool{}
	for file := range fragments {
		dirs[path.Dir(file)] = true
	}
	for _, e := range edits {
		changed[e.name], changed[e.oldName] = true, true
	}
	include := func(name string) bool {
		return dirs[path.Dir(name)] && !changed[name] && specKind(name) == domain.ProtocolOpenAPI
	}
	var builder openapi.ComponentBuilder
	err := withSelectedSnapshot(ctx, dir, r.BaseCommit, include, func(tree fs.FS) error {
		return fs.WalkDir(tree, ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			file, err := tree.Open(name)
			if err != nil {
				return err
			}
			defer file.Close()
			const limit = 2 << 20
			data, err := io.ReadAll(io.LimitReader(file, limit+1))
			if err != nil {
				return err
			}
			if len(data) > limit {
				return nil
			}
			raw := string(data)
			if strings.Contains(raw, "$ref") {
				if protocol, ok := discovery.DetectSpec(name, raw); ok && protocol == domain.ProtocolOpenAPI {
					builder.AddDocument(name, raw)
				}
			}
			return nil
		})
	})
	if err != nil {
		return err
	}
	idx := builder.Index()
	for _, file := range slices.Sorted(maps.Keys(fragments)) {
		uses := idx.Uses(file, 0)
		if len(uses) == 0 {
			continue
		}
		doc := slices.Sorted(maps.Keys(uses))[0]
		line := 0
		for _, use := range uses[doc] {
			if line == 0 || use.Lines[0] < line {
				line = use.Lines[0]
			}
		}
		example := "an unchanged document"
		if validImpactFile(doc) {
			example = fmt.Sprintf("%s:%d", doc, line)
		}
		r.SharedComponents = append(r.SharedComponents, SharedComponentGap{Path: file, Contracts: len(uses), Example: example, uses: uses})
	}
	return nil
}
