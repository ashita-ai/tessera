package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const recentLimit = 100

type reviewHistory struct {
	Head       string         `json:"head_commit"`
	Compared   int            `json:"compared_count"`
	Incomplete int            `json:"incomplete_count"`
	Truncated  bool           `json:"truncated"`
	Entries    []historyEntry `json:"entries"`
}

type historyEntry struct {
	Head         string    `json:"head_commit"`
	Base         string    `json:"base_commit"`
	At           time.Time `json:"committed_at"`
	Breaking     int       `json:"breaking_count"`
	Invalid      int       `json:"invalid_count"`
	PartialHints int       `json:"partial_hint_count,omitempty"`
	Contracts    int       `json:"contract_count"`
	Groups       int       `json:"wire_count"`
	Issues       int       `json:"wire_issue_count"`
	Summary      string    `json:"summary"`
	Error        string    `json:"error,omitempty"`
}

// Enumerate once before reviewing. A moving branch must not mix revisions.
// Only timestamps and object IDs leave Git. Subjects can contain information
// about other projects in a monorepo.
func recentHistory(ctx context.Context, dir, head string) (*reviewHistory, error) {
	if head == "" {
		head = "HEAD"
	}
	// One extra parent for the last pair, another to detect truncation.
	data, err := reviewGitCommand(ctx, dir, "rev-list", "--timestamp", "--first-parent",
		fmt.Sprintf("--max-count=%d", recentLimit+2), head, "--").Output()
	if err != nil {
		return nil, err
	}
	var commits []historyEntry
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
		commits = append(commits, historyEntry{Head: fields[1], At: at})
	}
	if len(commits) == 0 {
		return nil, errors.New("missing local Git history")
	}
	h := &reviewHistory{Head: commits[0].Head, Entries: []historyEntry{}, Truncated: len(commits) > recentLimit+1}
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
	batch, batchErr := loadHistoryBatch(ctx, dir, window)
	for i := 0; i < len(window)-1; i++ {
		e := commits[i]
		e.Base = commits[i+1].Head
		var report *reviewReport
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
		if e.Error != "" || e.Invalid > 0 || e.Issues > 0 {
			h.Incomplete++
		}
		if e.Summary != "" {
			h.Entries = append(h.Entries, e)
		}
	}
	return h, nil
}

func (e *historyEntry) summarize(r *reviewReport) {
	e.Breaking, e.Invalid, e.Contracts = r.Breaking, r.Invalid, len(r.Files)
	// Hints come only from unambiguous paths in an invalid file. Keep
	// them separate from verified breaks, including in mixed commits.
	var first *partialHint
	for _, file := range r.Files {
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
			switch g.Kind {
			case "renamed":
				e.Summary = fmt.Sprintf("JSON key renamed %q → %q", g.Before, g.After)
				if g.Candidate {
					e.Summary = fmt.Sprintf("Possible JSON key rename %q → %q", g.Before, g.After)
				}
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
		case e.Issues > 0:
			e.Summary = "Go JSON comparison incomplete"
		case e.Contracts > 0:
			e.Summary = "Contract edit in " + r.Files[0].Path
		}
	}
	// A key or file name can be large. Keep full details in the review.
	if utf8.RuneCountInString(e.Summary) > 200 {
		e.Summary = string([]rune(e.Summary)[:199]) + "…"
	}
}
