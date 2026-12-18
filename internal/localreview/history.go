package localreview

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ashita-ai/tessera/internal/domain"
)

const recentLimit = 100

type History struct {
	completed  map[string]routeComparison
	window     string
	pending    []RouteReplay
	audit      []RouteReplay
	Unchecked  *UncheckedRoutes   `json:"unchecked_routes,omitempty"`
	Routes     HistoryRouteSearch `json:"route_search"`
	Head       string             `json:"head_commit"`
	Compared   int                `json:"compared_count"`
	Incomplete int                `json:"incomplete_count"`
	Truncated  bool               `json:"truncated"`
	Entries    []HistoryEntry     `json:"entries"`
}

// Examples identify one concrete finding without including schema values,
// commit subjects or parser diagnostics. A full review may rank callers first.
type HistoryExample struct {
	FindingID string `json:"finding_id"`
	Rule      string `json:"rule"`
	Operation string `json:"operation,omitempty"`
	Field     string `json:"field_path,omitempty"`
}

type HistoryEntry struct {
	NewSDKRoutes        int `json:"new_sdk_routes,omitempty"`
	routeCandidate      bool
	ErrorBranches       int            `json:"go_error_branch_changes,omitempty"`
	SharedComponents    int            `json:"shared_component_gaps,omitempty"`
	ChangedTypes        int            `json:"changed_response_types,omitempty"`
	OptionalKeys        int            `json:"response_keys_made_optional,omitempty"`
	RemovedKeys         int            `json:"removed_response_keys,omitempty"`
	NewCalls            int            `json:"new_route_calls,omitempty"`
	NewReads            int            `json:"new_response_reads,omitempty"`
	ResponsesUnresolved int            `json:"response_maps_unresolved,omitempty"`
	Missing             int            `json:"missing_registrations,omitempty"`
	Warnings            int            `json:"warning_count,omitempty"`
	Example             HistoryExample `json:"example,omitzero"`
	Head                string         `json:"head_commit"`
	Base                string         `json:"base_commit"`
	At                  time.Time      `json:"committed_at"`
	Breaking            int            `json:"breaking_count"`
	Invalid             int            `json:"invalid_count"`
	PartialHints        int            `json:"partial_hint_count,omitempty"`
	Contracts           int            `json:"contract_count"`
	Groups              int            `json:"wire_count"`
	Issues              int            `json:"wire_issue_count"`
	Summary             string         `json:"summary"`
	Error               string         `json:"error,omitempty"`
}

// Enumerate once before reviewing. A moving branch must not mix revisions.
// Only timestamps and object IDs leave Git. Subjects can contain information
// about other projects in a monorepo.
func RecentHistory(ctx context.Context, dir, head string) (*History, error) {
	return recentHistory(ctx, dir, head, nil)
}

func recentHistory(ctx context.Context, dir, head string, prior *History) (*History, error) {
	if head == "" {
		head = "HEAD"
	}
	// One extra parent for the last pair, another to detect truncation.
	data, err := reviewGitCommand(ctx, dir, "rev-list", "--timestamp", "--first-parent",
		fmt.Sprintf("--max-count=%d", recentLimit+2), head, "--").Output()
	if err != nil {
		return nil, err
	}
	// Re-enumerate the entire bounded window. Deepening a shallow clone
	// can change the available parents without changing HEAD.
	completed := make(map[string]routeComparison)
	if prior != nil && prior.window != "" && prior.window == string(data) {
		if prior.Routes.Checked == min(prior.Routes.Candidates, historyRouteLimit) {
			return prior, nil
		}
		// Some full route checks timed out. Keep only completed comparisons
		// from this same first-parent window when retrying the rest.
		maps.Copy(completed, prior.completed)
	}
	var commits []HistoryEntry
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) != 2 || !reviewObjectID.MatchString(fields[1]) {
			return nil, errors.New("invalid Git history")
		}
		ts, err := strconv.ParseInt(fields[0], 10, 64)
		at := time.Unix(ts, 0).UTC()
		if err != nil || at.Year() < 1 || at.Year() > 9999 {
			return nil, errors.New("invalid Git timestamp")
		}
		commits = append(commits, HistoryEntry{Head: fields[1], At: at})
	}
	if len(commits) == 0 {
		return nil, errors.New("missing local Git history")
	}
	h := &History{completed: completed, Head: commits[0].Head, Entries: []HistoryEntry{}, Truncated: len(commits) > recentLimit+1}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	window := commits[:min(len(commits), recentLimit+1)]
	var compared []HistoryEntry
	batch, batchErr := loadHistoryBatch(ctx, dir, window)
	for i := 0; i < len(window)-1; i++ {
		e := commits[i]
		e.Base = commits[i+1].Head
		var report *Report
		if batchErr == nil {
			report, err = batch.compare(ctx, root, e)
		} else {
			report, err = reviewResolved(ctx, dir, e.Base, e.Base, e.Head, false)
		}
		if ctx.Err() != nil {
			h.Truncated = true
			break
		}
		h.Compared++
		if err != nil {
			e.Error = "Could not compare this pair of local commits."
			e.Summary = "Comparison unavailable"
		} else {
			e.summarize(report)
		}
		compared = append(compared, e)
	}
	if len(compared) > 0 {
		h.Routes, h.pending = reviewHistoryRoutes(ctx, dir, batch, compared, completed)
	}
	for _, e := range compared {
		if !e.routeCandidate {
			h.audit = append(h.audit, RouteReplay{Commit: e.Head, ExpectedBase: e.Base})
		}
		if e.Error != "" || e.Invalid > 0 || e.SharedComponents > 0 || e.Issues > 0 || e.ResponsesUnresolved > 0 {
			h.Incomplete++
		}
		if e.Summary != "" {
			h.Entries = append(h.Entries, e)
		}
	}
	// A partial enumeration or an unavailable filter must be retried.
	if len(compared) == len(window)-1 && h.Routes.Unscreened == 0 {
		h.window = string(data)
		for _, e := range h.Entries {
			if e.Error != "" {
				h.window = ""
				break
			}
		}
	}
	return h, nil
}

func (e *HistoryEntry) addContractExample(file File) {
	if file.Error != "" || file.Diff == nil {
		return
	}
	e.Warnings += file.Diff.WarningCount
	if e.Example.FindingID != "" {
		return
	}
	// In mixed commits, even a warning in an earlier file must yield to a break.
	want := domain.SeverityWarning
	if e.Breaking > 0 {
		want = domain.SeverityBreaking
	}
	for _, ch := range file.Diff.Changes {
		if ch.Severity != want {
			continue
		}
		e.Example = HistoryExample{FindingID: contractFindingID(file.Path, ch), Rule: ch.Code}
		if safeContextHit(ContextHit{Producer: "local", Operation: ch.Operation}) {
			e.Example.Operation = ch.Operation
		}
		if hintField.MatchString(ch.FieldPath) {
			e.Example.Field = ch.FieldPath
		}
		return
	}
}

func (e *HistoryEntry) summarize(r *Report) {
	e.SharedComponents = len(r.SharedComponents)
	e.Breaking, e.Invalid, e.Contracts = r.Breaking, r.Invalid, len(r.Files)
	// Hints come only from unambiguous paths in an invalid file. Keep
	// them separate from verified breaks, including in mixed commits.
	var first *PartialHint
	for _, file := range r.Files {
		e.addContractExample(file)
		if e.Summary == "" && file.Diff != nil && file.Diff.IsBreaking {
			e.Summary = "Breaking contract change in " + file.Path
		}
		if partial := file.Partial; partial != nil && len(partial.Hints) > 0 {
			e.PartialHints += len(partial.all)
			if first == nil {
				first = &partial.Hints[0]
			}
		}
	}
	if w := r.WireScan; w != nil {
		e.Groups, e.Issues = len(w.Groups), len(w.Issues)
		if w.Error != "" {
			e.Issues++
		}
		if e.Groups > 0 && e.Summary == "" {
			g := w.Groups[0]
			if len(g.Changes) > 0 && e.Example.FindingID == "" {
				e.Example = HistoryExample{FindingID: g.findingID(), Rule: "JSON_" + strings.ToUpper(g.Kind)}
			}
			switch g.Kind {
			case "renamed":
				e.Summary = fmt.Sprintf("JSON key renamed %q → %q", g.Before, g.After)
				if g.Candidate {
					e.Summary = fmt.Sprintf("Possible JSON key rename %q → %q", g.Before, g.After)
				}
			case "strict_addition":
				e.Summary = fmt.Sprintf("Older strict Go reader can reject new JSON key %q", g.After)
			case "shape_changed":
				e.Summary = fmt.Sprintf("JSON value type changed for %q", g.Before)
			default:
				e.Summary = fmt.Sprintf("JSON key no longer exposed %q", g.Before)
			}
		}
	}
	if e.Summary == "" {
		switch {
		case first != nil:
			e.Summary = "Provisional hint · " + first.Operation
			if first.Field != "" {
				e.Summary += " · " + first.Field
			}
			e.Summary += " · " + first.Summary
		case e.Invalid > 0:
			e.Summary = "Contract validation failed"
		case e.SharedComponents > 0:
			e.Summary = "Shared OpenAPI component comparison incomplete"
		case e.Issues > 0:
			e.Summary = "Go JSON comparison incomplete"
			for _, issue := range r.WireScan.Issues {
				if len(issue.Codecs) > 0 && issue.Codecs[0].Changed && e.Example.FindingID == "" {
					e.Example = HistoryExample{FindingID: wireGapID(issue), Rule: "GO_JSON_GAP"}
					e.Summary = "Custom Go encoding method changed · " + issue.Codecs[0].Method
					break
				}
			}
		case e.Contracts > 0:
			e.Summary = "Contract edit in " + r.Files[0].Path
		}
	}
	// A key or file name can be large. Keep full details in the review.
	if utf8.RuneCountInString(e.Summary) > 200 {
		e.Summary = string([]rune(e.Summary)[:199]) + "…"
	}
}
