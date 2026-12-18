package localreview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// PlanHistory follows physical lines, not operation identities. Never use a
// line edit as proof of a contract change or the first release of an API.
type PlanHistory struct {
	Commit string            `json:"commit,omitempty"`
	Sites  []PlanHistorySite `json:"sites,omitempty"`
	Scope  string            `json:"scope"`
}

type PlanHistorySite struct {
	Kind  string     `json:"kind"`
	File  string     `json:"file"`
	Start int        `json:"start"`
	End   int        `json:"end"`
	Edits []PlanEdit `json:"edits,omitempty"`
	Gap   string     `json:"gap,omitempty"`
}

type PlanEdit struct {
	Commit   string    `json:"commit"`
	At       time.Time `json:"committed_at"`
	Boundary bool      `json:"boundary,omitempty"`
}

func (t *PlanTarget) historySites() []PlanHistorySite {
	var sites []PlanHistorySite
	add := func(kind, location string) {
		if file, line := routeLocation(location); line > 0 && validImpactFile(file) {
			sites = append(sites, PlanHistorySite{Kind: kind, File: file, Start: line, End: line})
		}
	}
	add("registration", t.Registration)
	if h := t.Handler; h != nil && validImpactFile(h.File) && h.Start > 0 && h.End >= h.Start {
		sites = append(sites, PlanHistorySite{Kind: "handler", File: h.File, Start: h.Start, End: h.End})
	}
	add("declaration", t.Declaration)
	if t.Field != nil && len(t.Field.Encoders) > 0 {
		add("response_key", t.Field.Encoders[0].Location)
	}
	if len(t.Calls) > 0 {
		if read := t.Calls[0].Read; read != nil {
			add("possible_read", read.Location)
		} else if body := t.Calls[0].Body; body != nil {
			file, _ := routeLocation(t.Calls[0].Location)
			add("request_literal", fmt.Sprintf("%s:%d", file, max(body.KeyLine, body.ObjectLine)))
		} else {
			add("caller", t.Calls[0].Location)
		}
	}
	return sites
}

func (p *Project) planHistory(ctx context.Context, t *PlanTarget) *PlanHistory {
	out := &PlanHistory{Scope: "Up to three first-parent edits per cited line or handler. A boundary can be a shallow clone or root. Verify changes in Git before inferring intent."}
	out.Sites = t.historySites()
	if len(out.Sites) == 0 {
		out.Scope = "No exact source lines available for history."
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out.Commit = p.head
	if p.head == "" {
		var err error
		out.Commit, err = ResolveBase(ctx, p.dir, "HEAD")
		if err != nil {
			out.Scope = "Could not resolve the working checkout's HEAD."
			out.Sites = nil
			return out
		}
	}
	matches := map[string]bool{}
	for i := range out.Sites {
		site := &out.Sites[i]
		if p.head == "" {
			if _, ok := matches[site.File]; !ok {
				matches[site.File] = p.fileMatchesCommit(ctx, out.Commit, site.File)
			}
			if !matches[site.File] {
				site.Gap = "working_file_unverified"
				continue
			}
		}
		edits, err := p.rangeEdits(ctx, out.Commit, *site)
		if err != nil || len(edits) == 0 {
			site.Gap = "history_unavailable"
		} else {
			site.Edits = edits
		}
	}
	return out
}

// The configured --base can be unrelated to the current working files.
// Require byte equality with HEAD, including staged and unstaged changes.
// Hash a confined, bounded reader without applying any Git clean filters.
func (p *Project) fileMatchesCommit(ctx context.Context, commit, file string) bool {
	root, err := os.OpenRoot(p.dir)
	if err != nil {
		return false
	}
	defer root.Close()
	tree := contextTree{ctx: ctx, root: root}
	defer tree.close()
	f, err := tree.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > 8<<20 {
		return false
	}
	want, err := reviewGitCommand(ctx, p.dir, "rev-parse", "--verify", "--end-of-options", commit+":./"+file).Output()
	if err != nil {
		return false
	}
	cmd := reviewGitCommand(ctx, p.dir, "hash-object", "--no-filters", "--stdin")
	reader := &io.LimitedReader{R: f, N: info.Size() + 1}
	cmd.Stdin = reader
	got, err := cmd.Output()
	return err == nil && reader.N == 1 && string(got) == string(want)
}

func (p *Project) rangeEdits(ctx context.Context, commit string, site PlanHistorySite) ([]PlanEdit, error) {
	if !reviewObjectID.MatchString(commit) || !validImpactFile(site.File) || site.Start < 1 || site.End < site.Start {
		return nil, errors.New("invalid history location")
	}
	location := fmt.Sprintf("%d,%d:%s", site.Start, site.End, site.File)
	// Do not retrieve commit messages, authors, patches, notes or signatures.
	cmd := reviewGitCommand(ctx, p.dir, "log", "--first-parent", "--no-patch", "--no-ext-diff", "--no-textconv", "--no-notes", "--no-show-signature", "--no-decorate", "--no-color", "--format=%H %ct %P", "-n3", "-L", location, commit)
	data, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var edits []PlanEdit
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || !reviewObjectID.MatchString(fields[0]) || len(edits) == 3 {
			return nil, errors.New("invalid history row")
		}
		ts, err := strconv.ParseInt(fields[1], 10, 64)
		when := time.Unix(ts, 0).UTC()
		if err != nil || when.Year() < 1 || when.Year() > 9999 {
			return nil, errors.New("invalid commit time")
		}
		edits = append(edits, PlanEdit{Commit: fields[0], At: when, Boundary: len(fields) == 2})
	}
	return edits, nil
}
