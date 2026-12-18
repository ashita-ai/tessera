package localreview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/mcp"
)

var _ mcp.LocalProject = (*Project)(nil)

// Owned by one sequential stdio session. Only comparisons actually returned
// from history can be selected. Working files are read anew on each call.
type Project struct {
	dir, base, head string
	workspace       *discovery.Workspace
	server          *ServerConfig
	sourceOnly      bool
	frozenBase      string
	listed          map[string]string
	callers         reviewCallerIndex
	sourceIndexes
	pinnedReview  *Report
	pinnedWatch   *Report
	historyWindow *History
	repairs       [2]*RepairSnapshot
	lastTraffic   *TrafficComparison
}

func (p *Project) SourceOnly() bool { return p.workspace != nil || p.sourceOnly }

func (p *Project) HasServer() bool { return p.server != nil }

// WithServer configures optional read-only cross-repo server enrichment on this project.
func (p *Project) WithServer(cfg *ServerConfig) *Project {
	if cfg == nil {
		p.server = nil
	} else {
		copied := *cfg
		p.server = &copied
	}
	p.pinnedReview, p.pinnedWatch = nil, nil
	p.repairs = [2]*RepairSnapshot{}
	return p
}

func (p *Project) Dir() string  { return p.dir }
func (p *Project) Base() string { return p.base }
func (p *Project) Head() string { return p.head }

// NewWorkspaceProject creates a source-only local project backed by a multi-path workspace.
func NewWorkspaceProject(workspace *discovery.Workspace) *Project {
	return &Project{workspace: workspace}
}

// NewExploreProject creates a local project bound to an explore session.
func NewExploreProject(dir, base, head string, workspace *discovery.Workspace) *Project {
	return &Project{
		dir:        dir,
		base:       base,
		head:       head,
		workspace:  workspace,
		sourceOnly: base == "",
		listed:     make(map[string]string),
	}
}

func NewProject(ctx context.Context, dir, base, head string, baseSet, headSet bool) (*Project, error) {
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
		base, head, err = ResolvePair(ctx, dir, base, head)
		if err != nil {
			return nil, err
		}
	} else {
		// Tool availability stays fixed for the lifetime of an MCP session.
		// A folder without a commit still offers context and impact.
		_, err = ResolveBase(ctx, dir, base)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		sourceOnly = err != nil
	}
	return &Project{dir: dir, base: base, head: head, sourceOnly: sourceOnly, listed: make(map[string]string)}, nil
}

// A supplied SHA is an assertion, never a revision selector. Resolve the
// configured ref once and use that object for the rest of this comparison.
// A mismatch must not establish a new freeze baseline or reuse a cached page.
func (p *Project) checkedComparison(ctx context.Context, commit, expected string, freeze bool) (string, string, error) {
	base, head, err := p.comparison(commit)
	if err != nil || expected == "" {
		return base, head, err
	}
	if !reviewObjectID.MatchString(expected) {
		return "", "", errors.New("expected_base requires a full Git commit SHA")
	}
	if freeze && head == "" && p.frozenBase != "" {
		base = p.frozenBase
	}
	if !reviewObjectID.MatchString(base) {
		base, err = ResolveBase(ctx, p.dir, base)
		if err != nil {
			return "", "", errors.New("cannot resolve the configured Git baseline")
		}
	}
	if !strings.EqualFold(expected, base) {
		return "", "", fmt.Errorf("expected_base mismatch. This session uses base_commit %s. Verify the checkout and comparison before retrying", base)
	}
	return base, head, nil
}

// Agents alternate between finding pages and operation checks. Retain
// at most one immutable pair, with a separate report for each use. A
// watch requires candidate indexes and must never inherit server data
// or the review's gate. Working files always require a fresh comparison.
func (p *Project) retainPair(base, head string) {
	for _, last := range []*Report{p.pinnedReview, p.pinnedWatch} {
		if last != nil && (head == "" || last.HeadCommit != head || last.BaseCommit != base) {
			p.pinnedReview, p.pinnedWatch = nil, nil
			return
		}
	}
}

// Only the Git portion of a review is immutable. Prepare a fresh projection
// for the two surfaces that can acquire server evidence, even for pinned SHAs.
func (p *Project) liveReview(ctx context.Context, local *Report, server *ServerConfig) (*Report, error) {
	if server == nil {
		return local, nil
	}
	report := *local
	report.Files = slices.Clone(local.Files)
	if local.RouteScan != nil {
		scan := *local.RouteScan
		report.RouteScan = &scan
	}
	report.enrichFromServer(ctx, p.dir, &p.callers, server)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &report, nil
}

func (p *Project) loadReview(ctx context.Context, commit, expectedBase string, freeze bool, server *ServerConfig) (*Report, error) {
	base, head, selectionErr := p.checkedComparison(ctx, commit, expectedBase, freeze)
	if selectionErr != nil {
		return nil, selectionErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Local stdio requests are serialized. Only full Git object IDs can
	// reuse the last comparison. Recompute the brief for each page and
	// never reuse a working tree, even with a frozen baseline.
	p.retainPair(base, head)
	if last := p.pinnedReview; last != nil && last.freeze == freeze {
		return p.liveReview(ctx, last, server)
	}
	p.pinnedReview = nil
	var report *Report
	var err error
	if freeze {
		report, err = reviewFrozenRange(ctx, p.dir, base, head, &p.frozenBase)
	} else {
		report, err = reviewRange(ctx, p.dir, base, head)
	}
	if err != nil {
		return nil, errors.New("cannot compare tracked files. Check for a local Git baseline or use tessera_context to inspect the directory")
	}
	// Reuse the candidate discovery pass only for the session's configured
	// commit. History selections and working trees must never seed it.
	var visit targetVisitor
	indexes := p.sourceIndexes
	if p.pinnedTarget(report.HeadCommit) {
		visit = indexes.collect(p, nil)
	}
	p.callers.annotateTarget(ctx, p.dir, report, true, visit)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	live, err := p.liveReview(ctx, report, server)
	if err != nil {
		return nil, err
	}
	if live.reusableForPages() {
		p.pinnedReview = report
		if visit != nil {
			p.retainIndexes(indexes)
		}
	}
	return live, nil
}

func (p *Project) Review(ctx context.Context, req mcp.ReviewRequest) (any, error) {
	report, err := p.loadReview(ctx, req.Commit, req.ExpectedBase, req.Freeze, p.server)
	if err != nil {
		return nil, err
	}
	b, err := report.Brief(BriefPage{historyCommit: req.Commit, Limit: req.Limit, Offset: req.Offset, ID: req.FindingID, ExpectedReview: req.ExpectedReview}, false)
	if err != nil {
		return nil, err
	}
	b.continueReview(req.Commit, req.FindingID, req.Limit)
	return b, nil
}

func (b *Brief) continueReview(commit, finding string, limit int) {
	if b.Next > 0 {
		b.NextArguments = &mcp.ReviewRequest{
			Commit: commit, ExpectedBase: b.Base, ExpectedReview: b.ReviewID,
			FindingID: finding, Limit: limit, Offset: b.Next, Freeze: b.Freeze,
		}
	}
}

// Broken contracts and unsupported Go encodings are reproducible for a
// fixed pair. Retry failed reads, route scans and server lookups.
func (r *Report) reusableForPages() bool {
	return r.HeadCommit != "" && r.RouteScan != nil && r.RouteScan.Error == "" && !r.RouteScan.skippedCallers && !r.RouteScan.skippedNewCalls &&
		(r.CallerScan == nil || r.CallerScan.Error == "") &&
		(r.SQL == nil || !r.SQL.Partial) &&
		(r.WireScan == nil || r.WireScan.Error == "" && !r.WireScan.retryRead) &&
		(r.ServerScan == nil || (r.ServerScan.Status != "failed" && r.ServerScan.Status != "partial"))
}

func historyPriority(e HistoryEntry) int {
	switch {
	case e.Breaking > 0:
		return 0
	case e.Groups > 0 || e.ErrorBranches > 0 || e.Missing > 0 || e.RemovedKeys > 0 || e.ChangedTypes > 0 || e.OptionalKeys > 0 || e.NewReads > 0 || e.NewCalls > 0 || e.NewSDKRoutes > 0:
		return 1
	case e.PartialHints > 0:
		return 2
	case e.Error != "" || e.Invalid > 0 || e.ResponsesUnresolved > 0:
		return 3
	case e.Warnings > 0:
		return 4
	case e.Contracts == 0 && e.Issues > 0:
		return 6
	default:
		return 5
	}
}

func (p *Project) History(ctx context.Context, limit, offset int) (any, error) {
	return p.historyPage(ctx, p.head, limit, offset, nil)
}

func (p *Project) historyPage(ctx context.Context, head string, limit, offset int, prior *History) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Keep offsets on the same ranked window, even if HEAD moves or
	// the route search hits a different time limit. Offset zero refreshes it.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if offset == 0 || p.historyWindow == nil {
		window, err := recentHistory(ctx, p.dir, head, prior)
		if err != nil {
			return nil, errors.New("cannot read local Git history. Use tessera_context for a directory without commits")
		}
		if window != prior {
			slices.SortStableFunc(window.Entries, func(a, b HistoryEntry) int { return cmp.Compare(historyPriority(a), historyPriority(b)) })
			p.historyWindow = window
		}
	}
	h := *p.historyWindow
	if offset == 0 && len(h.pending) > 0 {
		h.Unchecked = p.routePage(h.pending, h.routeCursor("unchecked_routes", h.pending), 1, 0)
	}
	if offset == 0 && len(h.audit) > 0 {
		h.Routes.Audit = &RouteContinuation{Cursor: h.auditCursor()}
	}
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
	if slices.ContainsFunc(h.Entries, func(e HistoryEntry) bool { return e.PartialHints > 0 }) {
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

func (p *Project) comparison(commit string) (string, string, error) {
	if commit == "" {
		return p.base, p.head, nil
	}
	base, ok := p.listed[commit]
	if !ok {
		return "", "", errors.New("call tessera_history or tessera_preflight first and use a listed full head_commit from this session")
	}
	return base, commit, nil
}
