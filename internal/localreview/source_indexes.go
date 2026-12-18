package localreview

import (
	"context"
	"io/fs"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// Build both projections while the Git archive is open. A request owns a
// shallow copy until discovery succeeds. Never retain a tree or server data.
type sourceIndexes struct {
	impact        *impactIndex
	pinnedContext *contextIndex
}

func (p *Project) pinnedTarget(commit string) bool {
	return p.workspace == nil && commit == p.head && reviewObjectID.MatchString(commit)
}

func (idx *sourceIndexes) collect(p *Project, queries []impactQuery) targetVisitor {
	return func(tree fs.FS, found *discovery.AutoDetectResult) {
		if idx.pinnedContext == nil {
			idx.pinnedContext = p.buildContext(tree, found)
		}
		if idx.impact == nil {
			idx.impact = buildImpactIndex(tree, found, queries)
		}
	}
}

func (p *Project) scanIndexes(ctx context.Context, queries []impactQuery) (sourceIndexes, error) {
	idx := p.sourceIndexes
	if err := p.scanProject(ctx, idx.collect(p, queries)); err != nil {
		return sourceIndexes{}, err
	}
	p.retainIndexes(idx)
	return idx, nil
}

func (p *Project) retainIndexes(idx sourceIndexes) {
	if c := idx.pinnedContext; c != nil && len(c.base.Results)+len(c.paths) <= 50000 {
		p.pinnedContext = c
	}
	// The fallback for a truncated Go index depends on the requested files.
	// Reusing it would silently miss later locations.
	if idx.impact != nil && !idx.impact.wireTruncated {
		p.impact = idx.impact
	}
}
