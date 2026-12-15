package cli

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// Owned by one sequential stdio session. Only comparisons actually returned
// from history can be selected. Working files are read anew on each call.
type localProject struct {
	dir, base, head string
	workspace       *discovery.Workspace
	sourceOnly      bool
	frozenBase      string
	listed          map[string]string
	callers         reviewCallerIndex
	impact          *impactIndex
}

func (p *localProject) SourceOnly() bool { return p.workspace != nil || p.sourceOnly }

func newLocalProject(ctx context.Context, dir, base, head string, baseSet, headSet bool) (*localProject, error) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("--local requires an existing directory")
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, errors.New("cannot resolve the local project directory")
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if headSet && strings.TrimSpace(head) == "" {
		return nil, errors.New("--head requires a local Git revision")
	}
	if headSet && !baseSet {
		base = head + "^1"
	}
	// The ordinary working tree follows HEAD across edits and commits.
	// Explicit comparisons stay pinned, like the local explorer.
	sourceOnly := false
	if headSet || baseSet {
		base, head, err = resolveReviewPair(ctx, dir, base, head)
		if err != nil {
			return nil, err
		}
	} else {
		// Tool availability stays fixed for the lifetime of an MCP session.
		// A folder without a commit still offers context and impact.
		_, err = resolveReviewBase(ctx, dir, base)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		sourceOnly = err != nil
	}
	return &localProject{dir: dir, base: base, head: head, sourceOnly: sourceOnly, listed: make(map[string]string)}, nil
}

func (p *localProject) Review(ctx context.Context, commit, findingID string, limit, offset int, freeze bool) (any, error) {
	base, head, selectionErr := p.comparison(commit)
	if selectionErr != nil {
		return nil, selectionErr
	}
	var report *reviewReport
	var err error
	if freeze {
		report, err = reviewFrozenRange(ctx, p.dir, base, head, &p.frozenBase)
	} else {
		report, err = reviewRange(ctx, p.dir, base, head)
	}
	if err != nil {
		return nil, errors.New("cannot compare tracked files. Check for a local Git baseline or use tessera_context to inspect the directory")
	}
	p.callers.annotate(ctx, p.dir, report, true)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return report.brief(briefPage{limit: limit, offset: offset, id: findingID}, false)
}

func historyPriority(e historyEntry) int {
	switch {
	case e.Breaking > 0:
		return 0
	case e.Groups > 0:
		return 1
	case e.PartialHints > 0:
		return 2
	case e.Error != "" || e.Invalid > 0:
		return 3
	case e.Warnings > 0:
		return 4
	case e.Contracts == 0 && e.Issues > 0:
		return 6
	default:
		return 5
	}
}

func (p *localProject) History(ctx context.Context, limit, offset int) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	h, err := recentHistory(ctx, p.dir, p.head)
	if err != nil {
		return nil, errors.New("cannot read local Git history. Use tessera_context for a directory without commits")
	}
	slices.SortStableFunc(h.Entries, func(a, b historyEntry) int { return cmp.Compare(historyPriority(a), historyPriority(b)) })
	total := len(h.Entries)
	var next int
	h.Entries, next = reviewPage(h.Entries, limit, offset)
	for _, e := range h.Entries {
		p.listed[e.Head] = e.Base
	}
	result := map[string]any{
		"history": h, "total_matches": total, "omitted": total - len(h.Entries),
		"scope": "Local first-parent pairs, contract and Go JSON edits only. Breaking changes first, newest first within each priority. Use tessera_review for routes and callers.",
	}
	if slices.ContainsFunc(h.Entries, func(e historyEntry) bool { return e.PartialHints > 0 }) {
		result["note"] = "Partial hints are provisional. Use tessera_review with commit set to the listed head_commit. Repair the invalid contract and repeat the comparison before judging compatibility."
	}
	if next > 0 {
		result["next_offset"] = next
	}
	if h.Compared == 0 {
		result["note"] = "No commit pairs compared. Check available history and shallow clone depth."
	}
	return result, nil
}

func reviewPage[T any](items []T, limit, offset int) ([]T, int) {
	start := min(offset, len(items))
	end := start + min(limit, len(items)-start)
	if end < len(items) {
		return items[start:end], end
	}
	return items[start:end], 0
}

func (p *localProject) comparison(commit string) (string, string, error) {
	if commit == "" {
		return p.base, p.head, nil
	}
	base, ok := p.listed[commit]
	if !ok {
		return "", "", errors.New("call tessera_history first and use a listed full head_commit from this session")
	}
	return base, commit, nil
}
