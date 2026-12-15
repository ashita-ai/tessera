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
	pinnedReview    *reviewReport // last comparison, with candidate index only for watches
	historyWindow   *reviewHistory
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
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	page := briefPage{limit: limit, offset: offset, id: findingID}
	// Local stdio requests are serialized. Only full Git object IDs can
	// reuse the last comparison. Recompute the brief for each page and
	// never reuse a working tree, even with a frozen baseline.
	if last := p.pinnedReview; last != nil && last.candidate == nil && last.HeadCommit == head && last.BaseCommit == base && last.freeze == freeze {
		return last.brief(page, false)
	}
	p.pinnedReview = nil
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
	if report.reusableForPages() {
		p.pinnedReview = report
	}
	return report.brief(page, false)
}

// Broken contracts are reproducible for a fixed pair. A local read,
// analysis or route scan failure may disappear after the user retries.
func (r *reviewReport) reusableForPages() bool {
	return r.HeadCommit != "" && r.RouteScan != nil && r.RouteScan.Error == "" && !r.RouteScan.skippedCallers &&
		(r.CallerScan == nil || r.CallerScan.Error == "") &&
		(r.WireScan == nil || r.WireScan.Error == "" && len(r.WireScan.Issues) == 0)
}

func historyPriority(e historyEntry) int {
	switch {
	case e.Breaking > 0:
		return 0
	case e.Groups > 0 || e.Missing > 0:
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
	// Keep offsets on the same ranked window, even if HEAD moves or
	// the route search hits a different time limit. Offset zero refreshes it.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if offset == 0 || p.historyWindow == nil {
		window, err := recentHistory(ctx, p.dir, p.head)
		if err != nil {
			return nil, errors.New("cannot read local Git history. Use tessera_context for a directory without commits")
		}
		slices.SortStableFunc(window.Entries, func(a, b historyEntry) int { return cmp.Compare(historyPriority(a), historyPriority(b)) })
		p.historyWindow = window
	}
	h := *p.historyWindow
	total := len(h.Entries)
	var next int
	h.Entries, next = reviewPage(h.Entries, limit, offset)
	for _, e := range h.Entries {
		p.listed[e.Head] = e.Base
	}
	result := map[string]any{
		"history": &h, "total_matches": total, "omitted": total - len(h.Entries),
		"scope": "Local first-parent comparisons. Breaking changes first. Contract and Go JSON checks plus a limited search for missing HTTP registrations. Only selected pairs receive full route checks. Use tessera_review to inspect callers and verify a revision.",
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
