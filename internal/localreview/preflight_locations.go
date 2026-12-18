package localreview

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ashita-ai/tessera/internal/mcp"
)

// PreflightLocation keeps the requested coordinate and its evidence together.
// Several locations can refer to the same finding in matched_review.findings.
type PreflightLocation struct {
	mcp.SourceLocation
	Status       string       `json:"status"`
	Impact       ImpactReport `json:"impact"`
	MatchedTotal int          `json:"matched_total"`
	nextAction   string
	FindingIDs   []string `json:"finding_ids"`
}

func preflightQueries(req mcp.PreflightRequest) ([]impactQuery, error) {
	locations := req.Locations
	if locations == nil {
		locations = []mcp.SourceLocation{{File: req.File, Line: req.Line}}
	} else if req.File != "" || req.Line != 0 {
		return nil, errors.New("locations cannot be combined with file or line")
	}
	if len(locations) == 0 || len(locations) > mcp.MaxPreflightLocations {
		return nil, fmt.Errorf("provide between 1 and %d locations", mcp.MaxPreflightLocations)
	}
	queries := make([]impactQuery, 0, len(locations))
	for _, loc := range locations {
		if !validImpactFile(loc.File) || loc.Line < 0 || loc.Line > 2147483647 {
			return nil, errors.New("use a project-relative file path and an optional one-based line")
		}
		q := impactQuery{loc.File, loc.Line}
		if slices.Contains(queries, q) {
			return nil, errors.New("provide distinct locations")
		}
		queries = append(queries, q)
	}
	return queries, nil
}

func (p *Project) preflightLocations(ctx context.Context, req mcp.PreflightRequest, limit int) (PreflightReport, error) {
	queries, err := preflightQueries(req)
	if err != nil {
		return PreflightReport{}, err
	}
	out := PreflightReport{Version: 1, Mode: "batch", Unknowns: []string{}}
	server := p.server.forPreflight()
	var full *Brief
	var report *Report
	var incomplete bool
	if !p.SourceOnly() {
		report, err = p.loadReview(ctx, req.Commit, req.ExpectedBase, req.Freeze, server)
		if err != nil {
			return PreflightReport{}, err
		}
		out.Base, out.Head, out.Freeze, out.Gate = report.BaseCommit, report.HeadCommit, report.freeze, "pass"
		if len(report.edits) > 0 || report.HeadCommit != "" || req.Freeze || report.GateError(false) != nil {
			b, partial := report.fullBrief(BriefPage{}, false)
			full, incomplete = &b, partial
			out.Gate, out.GateReason = b.Gate, b.GateReason
		}
	}
	impacts, err := p.impactMany(ctx, out.Head, queries, limit, 0, server)
	if err != nil {
		return PreflightReport{}, err
	}
	out.Scope = impacts[0].Scope
	locations := make([]PreflightLocation, len(queries))
	var hits []*ImpactHit
	for i, q := range queries {
		r := impacts[i]
		// Lookup counts describe all producers requested together.
		if req.Locations != nil && r.ServerStatus != nil {
			out.ServerStatus, r.ServerStatus = r.ServerStatus, nil
		}
		locations[i] = PreflightLocation{
			SourceLocation: mcp.SourceLocation{File: q.file, Line: q.line},
			Status:         r.Status,
			nextAction:     r.NextAction,
			Impact:         r,
			FindingIDs:     []string{},
		}
		hits = append(hits, r.Results...)
		out.Unknowns = unionStrings(out.Unknowns, r.Unknowns)
	}
	var findings []BriefFinding
	if full != nil {
		out.MatchedReview = matchLocations(full, incomplete, locations, limit)
		findings = out.MatchedReview.Findings
		out.Unknowns = unionStrings(out.Unknowns, full.Unknowns)
		if other := out.MatchedReview.OtherFindings; other > 0 {
			target := req.File
			if target == "" {
				target = "the requested locations"
			}
			out.Unknowns = appendUnique(out.Unknowns, fmt.Sprintf("%d other finding(s) in this comparison did not match %s. Run tessera_preflight without a location or tessera_review to inspect the full comparison.", other, target))
		}
	}
	if !p.SourceOnly() {
		scopeFindingWatches(findings, out.Base, out.Head, req.Commit)
		for _, hit := range hits {
			hit.Watch = hit.Watch.forComparison(out.Base, out.Head, req.Commit)
		}
		out.WatchTargets = collectWatchTargets(limit, findings, hits)
		if len(locations) > 1 && len(findings) > 0 && !incomplete {
			p.callers.suggestControls(report, out.WatchTargets, locations, findings)
		}
	}
	for i := range locations {
		loc := &locations[i]
		loc.Impact.allMatches = nil
		if out.Status == "" || preflightPriority(loc.Status) > preflightPriority(out.Status) {
			out.Status, out.NextAction = loc.Status, loc.nextAction
		}
	}
	if req.Locations == nil {
		out.Mode, out.Impact = "impact", &locations[0].Impact
	} else {
		out.Locations = locations
	}
	return out, nil
}

// Walk the full comparison in priority order. Count each finding once in
// the union, even when both a handler and its caller point to it. A busy
// first location must not exhaust the display limit for later locations.
func matchLocations(full *Brief, incomplete bool, locations []PreflightLocation, limit int) *PreflightMatchedReview {
	m := &PreflightMatchedReview{
		Status: "no_findings", Gate: full.Gate, Freeze: full.Freeze, GateReason: full.GateReason,
		Base: full.Base, Head: full.Head, ReviewID: full.ReviewID, Coverage: full.Coverage, Findings: []BriefFinding{},
	}
	if incomplete && full.Total == 0 {
		m.Status = "incomplete"
		for i := range locations {
			locations[i].Status = m.Status
		}
	}
	for _, f := range full.Findings {
		status := "needs_review"
		if f.Kind == "breaking" || f.Kind == "incomplete" {
			status = f.Kind
		}
		matched, show := false, false
		for i := range locations {
			loc := &locations[i]
			if !preflightMatchesFinding(f, loc.File, loc.Line, loc.Impact) {
				continue
			}
			matched = true
			if loc.MatchedTotal == 0 || preflightPriority(status) > preflightPriority(loc.Status) {
				loc.Status = status
			}
			if loc.MatchedTotal == 0 {
				loc.nextAction = f.Action
			}
			loc.MatchedTotal++
			if loc.MatchedTotal <= limit {
				show = true
				loc.FindingIDs = append(loc.FindingIDs, f.ID)
			}
		}
		if !matched {
			m.OtherFindings++
			continue
		}
		m.MatchedTotal++
		if preflightPriority(status) > preflightPriority(m.Status) {
			m.Status = status
		}
		if show {
			if f.sql != nil && len(f.sql.CandidateUses) > 0 {
				f.focusSQL(locations)
			}
			m.Findings = append(m.Findings, f)
		}
	}
	return m
}

func preflightPriority(status string) int {
	switch status {
	case "breaking":
		return 5
	case "incomplete", "conflict":
		return 4
	case "needs_review":
		return 3
	case "unresolved":
		return 2
	default:
		return 1
	}
}

// Offer a control only from locations the agent provided. A field read
// can have no matching findings even when the operation itself changed.
// Evaluate the whole operation against the same report before suggesting it.
func (idx *reviewCallerIndex) suggestControls(r *Report, targets []WatchArguments, locations []PreflightLocation, findings []BriefFinding) {
	if idx.commit != r.BaseCommit || r.RouteScan == nil || r.RouteScan.skippedCallers || r.RouteScan.skippedNewCalls {
		return
	}
	for _, loc := range locations {
		hit := loc.Impact
		if loc.Status != "located" || loc.MatchedTotal != 0 || hit.Total != 1 || len(hit.Results) != 1 ||
			(r.HeadCommit == "" && (hit.QueryTracked == nil || !*hit.QueryTracked)) {
			continue
		}
		w := hit.Results[0].Watch
		if w == nil {
			continue
		}
		rule := OperationWatch{Service: w.Service, Operation: w.Operation, Mode: "any"}
		var check AgentWatchCheck
		found, err := idx.resolveWatch(&rule, &check, nil)
		if err != nil || !found || rule.SpecPath != w.SpecPath {
			continue
		}
		op, ok := idx.watchScope(rule)
		if !ok {
			continue
		}
		rule.registrationOperation = op
		if evaluateWatch(r, rule, true, nil).Status != "unchanged" {
			continue
		}
		for i, t := range targets {
			if t.ControlOperation != "" || t.Service != w.Service || t.Operation == w.Operation {
				continue
			}
			if slices.ContainsFunc(findings, func(f BriefFinding) bool {
				return f.Watch != nil && f.Watch.Service == t.Service && f.Watch.Operation == t.Operation && f.Watch.SpecPath == t.SpecPath
			}) {
				targets[i].ControlOperation = w.Operation
			}
		}
	}
}
