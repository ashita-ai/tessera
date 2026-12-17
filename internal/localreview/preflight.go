package localreview

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ashita-ai/tessera/internal/mcp"
)

// PreflightReport is the bounded, single-call response for tessera_preflight.
type PreflightReport struct {
	Version       int                     `json:"version"`
	Mode          string                  `json:"mode"`
	Scope         string                  `json:"scope"`
	Base          string                  `json:"base_commit,omitempty"`
	Head          string                  `json:"head_commit,omitempty"`
	Status        string                  `json:"status"`
	Gate          string                  `json:"gate,omitempty"`
	Freeze        bool                    `json:"freeze,omitempty"`
	GateReason    string                  `json:"gate_reason,omitempty"`
	Impact        *ImpactReport           `json:"impact,omitempty"`
	MatchedReview *PreflightMatchedReview `json:"matched_review,omitempty"`
	Review        *Brief                  `json:"review,omitempty"`
	RecentHistory *PreflightHistory       `json:"recent_history,omitempty"`
	Overview      *CheckoutContext        `json:"overview,omitempty"`
	WatchTargets  []PreflightWatchTarget  `json:"watch_targets,omitempty"`
	Unknowns      []string                `json:"unknowns"`
	NextAction    string                  `json:"next_action"`
}

// PreflightMatchedReview holds tracked diff findings correlated with the
// queried file/line while preserving the repository-wide comparison gate.
type PreflightMatchedReview struct {
	Status        string         `json:"status"`
	Gate          string         `json:"gate"`
	Freeze        bool           `json:"freeze,omitempty"`
	GateReason    string         `json:"gate_reason,omitempty"`
	Base          string         `json:"base_commit"`
	Head          string         `json:"head_commit,omitempty"`
	Coverage      BriefCoverage  `json:"coverage"`
	MatchedTotal  int            `json:"matched_total"`
	OtherFindings int            `json:"other_findings"`
	Findings      []BriefFinding `json:"findings"`
}

// PreflightHistory summarizes recent Git comparisons when the working tree is clean.
type PreflightHistory struct {
	Compared     int                `json:"compared_count"`
	Incomplete   int                `json:"incomplete_count"`
	Truncated    bool               `json:"truncated"`
	Routes       HistoryRouteSearch `json:"route_search"`
	TotalMatches int                `json:"total_matches"`
	Omitted      int                `json:"omitted"`
	Entries      []HistoryEntry     `json:"entries"`
	Note         string             `json:"note,omitempty"`
}

// PreflightWatchTarget carries arguments ready to pass directly to tessera_watch.
type PreflightWatchTarget struct {
	Service   string `json:"service"`
	Operation string `json:"operation"`
	SpecPath  string `json:"spec_path,omitempty"`
	Commit    string `json:"commit,omitempty"`
}

func (p *Project) Preflight(ctx context.Context, req mcp.PreflightRequest) (any, error) {
	return p.Check(ctx, req)
}

// Check runs the same bounded preflight for CLI and MCP clients.
func (p *Project) Check(ctx context.Context, req mcp.PreflightRequest) (PreflightReport, error) {
	if err := ctx.Err(); err != nil {
		return PreflightReport{}, err
	}
	if req.Line < 0 || (req.Line > 0 && req.File == "") {
		return PreflightReport{}, errors.New("line requires a project-relative file path and a positive line number")
	}
	if p.SourceOnly() && (req.Commit != "" || req.ExpectedBase != "" || req.Freeze) {
		return PreflightReport{}, errors.New("commit, expected_base and freeze require a local Git repository")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 5
	}
	limit = min(limit, 10)
	if req.File != "" && !validImpactFile(req.File) {
		return PreflightReport{}, errors.New("use a project-relative file path and an optional one-based line")
	}
	if p.SourceOnly() {
		return p.preflightSourceOnly(ctx, req, limit)
	}
	report, err := p.loadReview(ctx, req.Commit, req.ExpectedBase, req.Freeze)
	if err != nil {
		return PreflightReport{}, err
	}
	if req.File != "" {
		return p.preflightImpact(ctx, req, report, limit)
	}
	return p.preflightReview(ctx, req, report, limit)
}

func (p *Project) preflightSourceOnly(ctx context.Context, req mcp.PreflightRequest, limit int) (PreflightReport, error) {
	if req.File != "" {
		impact, err := p.impactAt(ctx, "", req.File, req.Line, limit, 0)
		if err != nil {
			return PreflightReport{}, err
		}
		return PreflightReport{
			Version:    1,
			Mode:       "impact",
			Scope:      impact.Scope,
			Status:     impact.Status,
			Impact:     &impact,
			Unknowns:   slices.Clone(impact.Unknowns),
			NextAction: impact.NextAction,
		}, nil
	}
	raw, err := p.Context(ctx, "", limit, 0)
	if err != nil {
		return PreflightReport{}, err
	}
	overview := raw.(CheckoutContext)
	status := "overview"
	if overview.TotalMatches == 0 {
		status = "empty"
	}
	return PreflightReport{
		Version:    1,
		Mode:       "overview",
		Scope:      overview.Scope,
		Status:     status,
		Overview:   &overview,
		Unknowns:   slices.Clone(overview.Unknowns),
		NextAction: overview.NextAction,
	}, nil
}

func (p *Project) preflightImpact(ctx context.Context, req mcp.PreflightRequest, report *Report, limit int) (PreflightReport, error) {
	impact, err := p.impactAt(ctx, report.HeadCommit, req.File, req.Line, limit, 0)
	if err != nil {
		return PreflightReport{}, err
	}
	out := PreflightReport{
		Version:    1,
		Mode:       "impact",
		Scope:      impact.Scope,
		Base:       report.BaseCommit,
		Head:       report.HeadCommit,
		Status:     impact.Status,
		Gate:       "pass",
		Freeze:     report.freeze,
		Impact:     &impact,
		Unknowns:   slices.Clone(impact.Unknowns),
		NextAction: impact.NextAction,
	}
	if len(report.edits) == 0 && report.HeadCommit == "" && !req.Freeze && report.GateError(false) == nil {
		out.WatchTargets = collectWatchTargets(req.Commit, limit, nil, impact.Results)
		return out, nil
	}

	full, incomplete := report.fullBrief(BriefPage{}, false)
	matched := make([]BriefFinding, 0)
	for _, f := range full.Findings {
		if preflightMatchesFinding(f, req.File, req.Line, impact) {
			matched = append(matched, f)
		}
	}
	matchedTotal := len(matched)
	otherFindings := len(full.Findings) - matchedTotal
	shown := matched[:min(matchedTotal, limit)]

	matchedStatus := "no_findings"
	switch {
	case slices.ContainsFunc(matched, func(f BriefFinding) bool { return f.Kind == "breaking" }):
		matchedStatus = "breaking"
	case slices.ContainsFunc(matched, func(f BriefFinding) bool { return f.Kind == "incomplete" }):
		matchedStatus = "incomplete"
	case matchedTotal > 0:
		matchedStatus = "needs_review"
	case incomplete && full.Total == 0:
		matchedStatus = "incomplete"
	}

	out.Base = full.Base
	out.Head = full.Head
	out.Gate = full.Gate
	out.Freeze = full.Freeze
	out.GateReason = full.GateReason
	out.MatchedReview = &PreflightMatchedReview{
		Status:        matchedStatus,
		Gate:          full.Gate,
		Freeze:        full.Freeze,
		GateReason:    full.GateReason,
		Base:          full.Base,
		Head:          full.Head,
		Coverage:      full.Coverage,
		MatchedTotal:  matchedTotal,
		OtherFindings: otherFindings,
		Findings:      shown,
	}
	if matchedStatus != "no_findings" {
		out.Status = matchedStatus
	}
	out.WatchTargets = collectWatchTargets(req.Commit, limit, shown, impact.Results)
	out.Unknowns = unionStrings(impact.Unknowns, full.Unknowns)
	if otherFindings > 0 {
		out.Unknowns = appendUnique(out.Unknowns, fmt.Sprintf("%d other finding(s) in this comparison did not match %s. Run tessera_preflight without file or tessera_review to inspect the full comparison.", otherFindings, req.File))
	}
	if len(shown) > 0 {
		out.NextAction = shown[0].Action
	}
	return out, nil
}

func (p *Project) preflightReview(ctx context.Context, req mcp.PreflightRequest, report *Report, limit int) (PreflightReport, error) {
	brief, err := report.Brief(BriefPage{Limit: limit, Offset: 0}, false)
	if err != nil {
		return PreflightReport{}, err
	}
	cleanWorkingTree := req.Commit == "" && p.head == "" && !brief.Coverage.TrackedEdits && brief.Status == "no_findings" && brief.Gate == "pass"
	if !cleanWorkingTree {
		return PreflightReport{
			Version:      1,
			Mode:         "review",
			Scope:        brief.Scope,
			Base:         brief.Base,
			Head:         brief.Head,
			Status:       brief.Status,
			Gate:         brief.Gate,
			Freeze:       brief.Freeze,
			GateReason:   brief.GateReason,
			Review:       &brief,
			WatchTargets: collectWatchTargets(req.Commit, limit, brief.Findings, nil),
			Unknowns:     slices.Clone(brief.Unknowns),
			NextAction:   brief.NextAction,
		}, nil
	}

	out := PreflightReport{
		Version:    1,
		Mode:       "clean_history",
		Scope:      brief.Scope,
		Base:       brief.Base,
		Head:       brief.Head,
		Status:     brief.Status,
		Gate:       brief.Gate,
		Freeze:     brief.Freeze,
		GateReason: brief.GateReason,
		Review:     &brief,
		Unknowns:   slices.Clone(brief.Unknowns),
		NextAction: brief.NextAction,
	}
	rawHist, histErr := p.History(ctx, min(limit, 3), 0)
	if histErr != nil {
		if ctx.Err() != nil {
			return PreflightReport{}, ctx.Err()
		}
		out.Unknowns = appendUnique(out.Unknowns, "Could not inspect recent Git history. Use tessera_context or pass a file to tessera_preflight.")
		return out, nil
	}
	histMap, _ := rawHist.(map[string]any)
	h, _ := histMap["history"].(*History)
	if h == nil {
		return out, nil
	}
	entries := h.Entries
	if entries == nil {
		entries = []HistoryEntry{}
	}
	totalMatches, _ := histMap["total_matches"].(int)
	omitted, _ := histMap["omitted"].(int)
	note, _ := histMap["note"].(string)
	recent := PreflightHistory{
		Compared:     h.Compared,
		Incomplete:   h.Incomplete,
		Truncated:    h.Truncated,
		Routes:       h.Routes,
		TotalMatches: totalMatches,
		Omitted:      omitted,
		Entries:      entries,
		Note:         note,
	}
	out.RecentHistory = &recent
	if recent.Note != "" {
		out.Unknowns = appendUnique(out.Unknowns, recent.Note)
	}
	if recent.Truncated {
		out.Unknowns = appendUnique(out.Unknowns, "Recent history was truncated at the scan limit. Check tessera_history or compare explicit commits with --head.")
	}
	if recent.Routes.Limited {
		out.Unknowns = appendUnique(out.Unknowns, "History route checks covered only selected candidate pairs. Use tessera_review with --head for a specific commit.")
	}
	switch {
	case len(recent.Entries) > 0 && recent.Entries[0].PartialHints > 0:
		out.NextAction = fmt.Sprintf("Working tree is clean. Pass commit %q to tessera_preflight or tessera_review to inspect provisional hints in the top recent change. Hints are provisional; repair invalid contracts before judging compatibility.", recent.Entries[0].Head)
	case len(recent.Entries) > 0:
		out.NextAction = fmt.Sprintf("Working tree is clean. Pass commit %q to tessera_preflight or tessera_review to inspect the top recent change, or pass a file to trace impact.", recent.Entries[0].Head)
	case recent.Compared == 0:
		out.NextAction = "Working tree is clean and no prior commit pairs were available. Pass a file to tessera_preflight or search with tessera_context."
	default:
		out.NextAction = "Working tree is clean and no contract, Go JSON, or route findings appeared in recent history. Pass a file to tessera_preflight or search with tessera_context."
	}
	return out, nil
}

func preflightMatchesFinding(f BriefFinding, file string, line int, impact ImpactReport) bool {
	// A line that reads a different top-level key is still a caller of
	// this operation. Keep the unrelated finding in the repository gate
	// and other_findings. For a contract, require evidence that the field
	// is an exact JSON success property before narrowing the line match.
	if impact.Status == "located" && impact.Total == 1 && len(impact.Results) == 1 && f.Field != "" && f.Direction == "response" {
		h := impact.Results[0]
		if len(h.MatchedBy) == 1 && h.MatchedBy[0] == "response_read" && len(h.readFields) > 0 && !h.readFields[f.Field] {
			if f.Rule == "GO_RESPONSE_KEY_REMOVED" || f.Rule == "GO_RESPONSE_KEY_MADE_OPTIONAL" || slices.ContainsFunc(f.Evidence, func(e BriefEvidence) bool {
				return e.PossibleRead.Field == f.Field && e.Operation == h.Operation && e.Producer == h.Service
			}) {
				return false
			}
		}
	}
	if impact.Total > 0 && findingMatchesImpactOps(f, impact.Results) {
		return true
	}
	fFile, fLine := splitFileLine(f.Path)
	if fFile == file {
		switch {
		case f.Rule == "INVALID_CONTRACT", f.Rule == "CONTRACT_REMOVED", f.Rule == "GO_JSON_GAP":
			return true
		case f.Rule == "REGISTRATION_MISSING", impact.Total == 0:
			if line == 0 || fLine == 0 || fLine == line {
				return true
			}
		}
	}
	if f.Kind == "go_json" || impact.Total == 0 {
		for _, e := range f.Evidence {
			if evidenceMatchesFile(e, file, line) {
				return true
			}
		}
	}
	return false
}

func findingMatchesImpactOps(f BriefFinding, hits []*ImpactHit) bool {
	matchOp := func(service, op string) bool {
		if service == "" || op == "" {
			return false
		}
		for _, h := range hits {
			if h.Service == service && h.Operation == op {
				return true
			}
		}
		return false
	}
	if f.Watch != nil && matchOp(f.Watch.Service, f.Watch.Operation) {
		return true
	}
	for _, e := range f.Evidence {
		if matchOp(e.Producer, e.Operation) {
			return true
		}
	}
	if f.Path != "" {
		fFile, _ := splitFileLine(f.Path)
		for _, h := range hits {
			if !slices.ContainsFunc(h.Specs, func(s ImpactSpec) bool { return s.Path == fFile }) {
				continue
			}
			if f.Operation == h.Operation {
				return true
			}
			if slices.ContainsFunc(f.Evidence, func(e BriefEvidence) bool { return e.Kind == "operation" && e.Operation == h.Operation }) {
				return true
			}
		}
	}
	return false
}

func evidenceMatchesFile(e BriefEvidence, file string, line int) bool {
	for _, loc := range []string{
		e.Base, e.Target, e.Call, e.Registration, e.Decode, e.Encode,
		e.Declaration, e.PossibleRead.Body, e.PossibleRead.Location, e.PossibleRead.ClientCall,
	} {
		if loc == "" {
			continue
		}
		locFile, locLine := splitFileLine(loc)
		if locFile != file {
			continue
		}
		if line == 0 || locLine == 0 || locLine == line {
			return true
		}
	}
	return false
}

func splitFileLine(loc string) (string, int) {
	if file, line := routeLocation(loc); file != "" {
		return file, line
	}
	return loc, 0
}

func collectWatchTargets(commit string, limit int, findings []BriefFinding, hits []*ImpactHit) []PreflightWatchTarget {
	type key struct{ service, op, spec, commit string }
	seen := map[key]bool{}
	var out []PreflightWatchTarget
	add := func(w *WatchArguments) {
		if w == nil || len(out) >= limit {
			return
		}
		k := key{w.Service, w.Operation, w.SpecPath, commit}
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, PreflightWatchTarget{
			Service:   w.Service,
			Operation: w.Operation,
			SpecPath:  w.SpecPath,
			Commit:    commit,
		})
	}
	for _, f := range findings {
		add(f.Watch)
	}
	for _, h := range hits {
		add(h.Watch)
	}
	return out
}

func unionStrings(a, b []string) []string {
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		out = appendUnique(out, s)
	}
	for _, s := range b {
		out = appendUnique(out, s)
	}
	return out
}

func appendUnique(items []string, s string) []string {
	if s == "" || slices.Contains(items, s) {
		return items
	}
	return append(items, s)
}
