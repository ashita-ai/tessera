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
	ServerStatus  *ServerLookupStatus     `json:"server_status,omitempty"`
	Locations     []PreflightLocation     `json:"locations,omitempty"`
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
	WatchTargets  []WatchArguments        `json:"watch_targets,omitempty"`
	Unknowns      []string                `json:"unknowns"`
	NextAction    string                  `json:"next_action"`
}

// PreflightMatchedReview holds tracked diff findings correlated with the
// queried file/line while preserving the repository-wide comparison gate.
type PreflightMatchedReview struct {
	ReviewID      string         `json:"review_id"`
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
	Head         string             `json:"head_commit"`
	Reused       bool               `json:"reused,omitempty"`
	Unchecked    *UncheckedRoutes   `json:"unchecked_routes,omitempty"`
	Compared     int                `json:"compared_count"`
	Incomplete   int                `json:"incomplete_count"`
	Truncated    bool               `json:"truncated"`
	Routes       HistoryRouteSearch `json:"route_search"`
	TotalMatches int                `json:"total_matches"`
	Omitted      int                `json:"omitted"`
	Entries      []HistoryEntry     `json:"entries"`
	Note         string             `json:"note,omitempty"`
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
	limit = min(limit, mcp.MaxPreflightResults)
	if req.File != "" || req.Locations != nil {
		return p.preflightLocations(ctx, req, limit)
	}
	if p.SourceOnly() {
		return p.preflightSourceOnly(ctx, limit)
	}
	report, err := p.loadReview(ctx, req.Commit, req.ExpectedBase, req.Freeze, p.server)
	if err != nil {
		return PreflightReport{}, err
	}
	return p.preflightReview(ctx, req, report, limit)
}

func (p *Project) preflightSourceOnly(ctx context.Context, limit int) (PreflightReport, error) {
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

func (p *Project) preflightReview(ctx context.Context, req mcp.PreflightRequest, report *Report, limit int) (PreflightReport, error) {
	brief, err := report.Brief(BriefPage{historyCommit: req.Commit, Limit: limit}, false)
	if err != nil {
		return PreflightReport{}, err
	}
	brief.continueReview(req.Commit, "", limit)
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
			WatchTargets: collectWatchTargets(limit, brief.Findings, nil),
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
	// Use the exact commit just compared. HEAD may have advanced since
	// the working-tree check. Only committed history can be reused.
	prior := p.historyWindow
	rawHist, histErr := p.historyPage(ctx, brief.Base, min(limit, 3), 0, prior)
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
		Head:         h.Head,
		Reused:       prior == p.historyWindow,
		Unchecked:    h.Unchecked,
		Compared:     h.Compared,
		Incomplete:   h.Incomplete,
		Truncated:    h.Truncated,
		Routes:       h.Routes,
		TotalMatches: totalMatches,
		Omitted:      omitted,
		Entries:      entries,
		Note:         note,
	}
	if recent.Reused {
		recent.Routes.Reused = recent.Routes.Checked
	}
	out.RecentHistory = &recent
	if recent.Note != "" {
		out.Unknowns = appendUnique(out.Unknowns, recent.Note)
	}
	if recent.Truncated {
		out.Unknowns = appendUnique(out.Unknowns, "Recent history was truncated at the scan limit. Check tessera_history or compare explicit commits with --head.")
	}
	if recent.Unchecked != nil {
		out.Unknowns = appendUnique(out.Unknowns, "History route checks covered only selected candidate pairs. Pass unchecked_routes.preflight_arguments items to tessera_preflight for full comparisons and next_arguments to tessera_history for more candidates.")
	} else if recent.Routes.Limited {
		out.Unknowns = appendUnique(out.Unknowns, "History route checks were incomplete. Use tessera preflight --head with a specific local commit.")
	}
	switch {
	case len(recent.Entries) > 0 && recent.Entries[0].PartialHints > 0:
		out.NextAction = fmt.Sprintf("Working tree is clean. Pass commit %q to tessera_preflight or tessera_review to inspect provisional hints in the top recent change. Hints are provisional; repair invalid contracts before judging compatibility.", recent.Entries[0].Head)
	case len(recent.Entries) > 0:
		out.NextAction = fmt.Sprintf("Working tree is clean. Pass commit %q to tessera_preflight or tessera_review to inspect the top recent change, or pass a file to trace impact.", recent.Entries[0].Head)
	case recent.Unchecked != nil:
		out.NextAction = "Working tree is clean. Check the first unverified route candidate with tessera_preflight using recent_history.unchecked_routes.preflight_arguments[0]."
	case recent.Compared == 0:
		out.NextAction = "Working tree is clean and no prior commit pairs were available. Pass a file to tessera_preflight or search with tessera_context."
	default:
		out.NextAction = "Working tree is clean and no contract, Go JSON, or route findings appeared in recent history. Pass a file to tessera_preflight or search with tessera_context."
	}
	return out, nil
}

func preflightMatchesFinding(f BriefFinding, file string, line int, impact ImpactReport) bool {
	if f.sql != nil {
		// A baseline query may have moved or changed in the candidate.
		// Match candidate queries, including those beyond the evidence page.
		for _, use := range f.sql.CandidateUses {
			if use.File == file && (line == 0 || use.Line == line) {
				return true
			}
		}
		for _, at := range f.sql.AlsoAdded {
			path, number := splitFileLine(at)
			if path == file && (line == 0 || number == line) {
				return true
			}
		}
		path, number := splitFileLine(f.sql.Path)
		return path == file && (line == 0 || number == line)
	}
	// A line that reads a different top-level key is still a caller of
	// this operation. Keep the unrelated finding in the repository gate
	// and other_findings. For a contract, require evidence that the field
	// is an exact JSON success property before narrowing the line match.
	if impact.Status == "located" && impact.Total == 1 && len(impact.Results) == 1 && f.Field != "" && f.Direction == "response" {
		h := impact.Results[0]
		if len(h.MatchedBy) == 1 && h.MatchedBy[0] == "response_read" && len(h.readFields) > 0 && !h.readFields[f.Field] {
			if f.Rule == "GO_RESPONSE_KEY_REMOVED" || f.Rule == "GO_RESPONSE_TYPE_CHANGED" || f.Rule == "GO_RESPONSE_KEY_MADE_OPTIONAL" || f.Rule == "GO_RESPONSE_READER_FIRST" || slices.ContainsFunc(f.Evidence, func(e BriefEvidence) bool {
				return e.PossibleRead.Field == f.Field && e.Operation == h.Operation && e.Producer == h.Service
			}) {
				return false
			}
		}
	}
	// A direct read of a different top-level field is an operation lead,
	// not evidence for this field. Keep reused tags in scope since the
	// candidate can read the same number through a new name.
	if impact.Status == "located" && impact.Total == 1 && len(impact.Results) == 1 && f.Field != "" && f.Rule != "GRPC_FIELD_NUMBER_REUSED" {
		h := impact.Results[0]
		if len(h.MatchedBy) == 1 && h.MatchedBy[0] == "payload_read" && h.PayloadField != nil && h.PayloadField.Name != f.Field && f.queueUses[reviewOperation{h.Service, h.Operation}] {
			return false
		}
	}
	hits := impact.Results
	if impact.allMatches != nil {
		hits = impact.allMatches
	}
	if impact.Total > 0 && findingMatchesImpactOps(f, hits) {
		return true
	}
	if issue := f.goIssue; issue != nil {
		// Match the target method body even if its evidence is on another
		// page. An old line number could now point to unrelated code.
		inSpan := func(loc string, end int) bool {
			path, start := splitFileLine(loc)
			return path == file && (line == 0 || line >= start && line <= end)
		}
		if inSpan(issue.Location, issue.TypeEnd) {
			return true
		}
		for _, tag := range issue.RemovedTags {
			if e := tag.Embedded; e != nil {
				if path, n := splitFileLine(e.Declaration); path == file && (line == 0 || line == n) {
					return true
				}
			}
		}
		for _, m := range issue.Codecs {
			if inSpan(m.Target, m.TargetEnd) || (line == 0 && m.Target == "" && inSpan(m.Base, 0)) {
				return true
			}
		}
		return false
	}
	if m := f.PossibleMove; m != nil {
		// Only the new registration and handler are leads. A caller of
		// the new route is not evidence that it used the removed route.
		path, n := splitFileLine(m.Registration)
		h := m.TargetHandler
		if path == file && (line == 0 || n == line) || h.File == file && (line == 0 || line >= h.Start && line <= h.End) {
			return true
		}
		if impact.Total > 0 {
			return false
		}
	}
	fFile, fLine := splitFileLine(f.Path)
	if fFile == file {
		switch {
		case f.Rule == "SHARED_COMPONENT_CHANGED", f.Rule == "INVALID_CONTRACT", f.Rule == "CONTRACT_REMOVED", f.Rule == "GO_JSON_GAP":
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
	for _, h := range hits {
		if f.queueUses[reviewOperation{h.Service, h.Operation}] {
			return true
		}
	}
	for _, link := range f.codecLinks {
		if matchOp(link.watch.Service, link.watch.Operation) {
			return true
		}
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
	if c := e.CandidateCall; c != nil {
		for _, loc := range []string{c.Call, c.Registration} {
			if name, n := splitFileLine(loc); name == file && (line == 0 || line == n) {
				return true
			}
		}
	}
	for _, loc := range []string{
		e.Base, e.Target, e.Call, e.Registration, e.Decode, e.Encode, e.StrictAt, e.Helper,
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

func collectWatchTargets(limit int, findings []BriefFinding, hits []*ImpactHit) []WatchArguments {
	var out []WatchArguments
	add := func(w *WatchArguments) {
		if w != nil && len(out) < limit && !slices.Contains(out, *w) {
			out = append(out, *w)
		}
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
