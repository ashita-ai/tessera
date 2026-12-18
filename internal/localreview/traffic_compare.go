package localreview

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/mcp"
)

// TrafficComparison keeps one bounded snapshot for sequential stdio calls.
// Only row numbers, counts and matched source coordinates survive the call.
// Neither the supplied templates nor the comparison are written to storage.
type TrafficComparison struct {
	MissingCallerArguments map[string]any `json:"missing_caller_arguments,omitempty"`
	expectedBase           string
	ID                     string            `json:"traffic_id"`
	Scope                  string            `json:"scope"`
	Commit                 string            `json:"commit,omitempty"`
	Base                   string            `json:"base_commit,omitempty"`
	Previous               TrafficTotals     `json:"previous"`
	Current                TrafficTotals     `json:"current"`
	Paired                 int               `json:"paired_groups"`
	Total                  int               `json:"total_groups"`
	Matched                int               `json:"filtered_groups"`
	Offset                 int               `json:"offset"`
	Results                []TrafficChange   `json:"results"`
	UncheckedArguments     map[string]any    `json:"unchecked_arguments,omitempty"`
	UnlistedArguments      map[string]any    `json:"unlisted_arguments,omitempty"`
	Next                   map[string]any    `json:"next_arguments,omitempty"`
	Preflight              *TrafficPreflight `json:"preflight_arguments,omitempty"`
	OmittedSites           int               `json:"omitted_locations,omitempty"`
	Unknowns               []string          `json:"unknowns"`
}

type TrafficTotals struct {
	WithoutStaticCaller       int64            `json:"without_static_caller,omitempty"`
	ServerErrorsWithoutCaller int64            `json:"5xx_without_static_caller,omitempty"`
	ResponseCoverage          ResponseCoverage `json:"response_coverage"`
	Checked                   int64            `json:"responses_checked"`
	Unlisted                  int64            `json:"responses_unlisted"`
	Records                   int64            `json:"records"`
	Matched                   int64            `json:"matched"`
	Ambiguous                 int64            `json:"ambiguous"`
	Unmatched                 int64            `json:"unmatched"`
	WithoutRoute              int64            `json:"without_route"`
	BaselineOnly              int64            `json:"baseline_only,omitempty"`
	ClientErrors              int64            `json:"4xx"`
	ServerErrors              int64            `json:"5xx"`
	Unlocated                 int64            `json:"unlocated_5xx"`
}

type TrafficChange struct {
	StaticCallers    *int `json:"static_callers,omitempty"`
	statusMatches    map[int]string
	ResponseCheck    string         `json:"response_check,omitempty"`
	SpecPath         string         `json:"spec_path,omitempty"`
	StatusMatches    map[int]string `json:"status_matches,omitempty"`
	writes           []discovery.HTTPStatusWrite
	PossibleWrites   []discovery.HTTPStatusWrite `json:"possible_writes,omitempty"`
	NextWrites       map[string]any              `json:"next_writes_arguments,omitempty"`
	WriteCount       int                         `json:"possible_write_count,omitempty"`
	width            int
	Match            string          `json:"match"`
	Producer         string          `json:"producer,omitempty"`
	Operation        string          `json:"operation,omitempty"`
	Registration     string          `json:"registration,omitempty"`
	Candidates       int             `json:"candidates,omitempty"`
	BaseMatch        string          `json:"base_match,omitempty"`
	BaseRegistration string          `json:"base_registration,omitempty"`
	Watch            *WatchArguments `json:"watch_arguments,omitempty"`
	PreviousRows     []int           `json:"previous_rows,omitempty"`
	CurrentRows      []int           `json:"current_rows,omitempty"`
	Previous         map[int]int64   `json:"previous,omitempty"`
	Current          map[int]int64   `json:"current,omitempty"`
	Collector        *CollectorHints `json:"possible_otlp_exports,omitempty"`
	Presence         string          `json:"presence"`
	ServerDelta      *int64          `json:"5xx_delta,omitempty"`
	ClientDelta      *int64          `json:"4xx_delta,omitempty"`
}

func (p *Project) CompareTraffic(ctx context.Context, req mcp.TrafficComparisonRequest) (any, error) {
	if req.Offset < 0 || req.Limit < 1 || req.Limit > 20 || !safeContextHit(ContextHit{Producer: "local", Operation: req.Query}) {
		return nil, fmt.Errorf("use a short operation, service or location filter and a valid page")
	}
	if req.ID != "" {
		if p.lastTraffic == nil || p.lastTraffic.ID != req.ID {
			return nil, fmt.Errorf("traffic comparison expired. Resend both windows in this session")
		}
		if req.WriteGroup != 0 {
			return p.lastTraffic.writePage(req)
		}
	} else {
		if len(req.Previous) == 0 || len(req.Current) == 0 {
			return nil, fmt.Errorf("provide at least one count in each window")
		}
		// Join before matching. In a working tree a second scan might read
		// different files, and a baseline lookup might see a different scope.
		rows := slices.Concat(req.Previous, req.Current)
		report, err := p.trafficReport(ctx, rows, req.CompareBase, len(req.Previous))
		if err != nil {
			return nil, err
		}
		p.lastTraffic = compareTraffic(report, rows, len(req.Previous))
		if p.pinnedTarget(p.head) && !p.SourceOnly() {
			p.lastTraffic.expectedBase = p.base
		}
	}
	return p.lastTraffic.page(req), nil
}

func (r TrafficComparison) page(req mcp.TrafficComparisonRequest) TrafficComparison {
	query := strings.ToLower(strings.TrimSpace(req.Query))
	all := r.Results
	r.Results = []TrafficChange{}
	r.Offset = req.Offset
	drill := func(response, caller string) map[string]any {
		args := map[string]any{"traffic_id": r.ID, "limit": req.Limit}
		if response != "" {
			args["response_check"] = response
		}
		if caller != "" {
			args["caller_check"] = caller
		}
		if query != "" {
			args["query"] = req.Query
		}
		return args
	}
	for i, hit := range all {
		if !hit.matchesResponse(req.ResponseCheck) || !hit.matchesCaller(req.CallerCheck) {
			continue
		}
		h := ContextHit{Producer: hit.Producer, Operation: hit.Operation, Registration: hit.Registration}
		if hit.Watch != nil {
			h.Producer, h.Operation, h.Registration = hit.Watch.Service, hit.Watch.Operation, hit.BaseRegistration
		}
		if query != "" && !h.matches(query) {
			continue
		}
		if req.CallerCheck == "" && r.MissingCallerArguments == nil && hit.matchesCaller("missing") {
			r.MissingCallerArguments = drill(req.ResponseCheck, "missing")
		}
		if req.ResponseCheck == "" {
			if r.UnlistedArguments == nil && hit.ResponseCheck == "unlisted" {
				r.UnlistedArguments = drill("unlisted", req.CallerCheck)
			}
			if r.UncheckedArguments == nil && hit.matchesResponse("unchecked") {
				r.UncheckedArguments = drill("unchecked", req.CallerCheck)
			}
		}
		r.Matched++
		if r.Matched <= req.Offset || len(r.Results) >= req.Limit {
			continue
		}
		if query != "" {
			hit.PossibleWrites, hit.NextWrites = hit.writeSlice(r.ID, i+1, 0)
		}
		if query != "" || req.ResponseCheck != "" {
			hit.StatusMatches = hit.statusMatches
		}
		r.Results = append(r.Results, hit)
	}
	if end := min(req.Offset, r.Matched) + len(r.Results); end < r.Matched {
		r.Next = drill(req.ResponseCheck, req.CallerCheck)
		r.Next["offset"] = end
	}
	r.selectPreflight(query != "" || req.ResponseCheck != "" || req.CallerCheck != "")
	if slices.ContainsFunc(r.Results, func(hit TrafficChange) bool { return hit.WriteCount > 0 }) {
		if query == "" {
			r.Unknowns = append(slices.Clone(r.Unknowns), "For possible status writes, pass traffic_id and query with the exact operation.")
		} else {
			r.Unknowns = append(slices.Clone(r.Unknowns), "Possible 4xx/5xx sites, eight per route per page. Lines default to the registration file. Check guards and traces. Other paths can return the same status.")
		}
	}
	return r
}

func (h TrafficChange) matchesCaller(filter string) bool {
	if filter == "" {
		return true
	}
	if h.StaticCallers == nil {
		return false
	}
	return filter == "missing" && *h.StaticCallers == 0 || filter == "present" && *h.StaticCallers > 0
}

func safeStatusWrite(w discovery.HTTPStatusWrite) bool {
	return validImpactFile(w.File) && (w.ForwardedFile == "" || validImpactFile(w.ForwardedFile))
}

// Keep one reference to the original sites. A registration can serve
// many routes and each route can have a different set of logged statuses.
func (h TrafficChange) writeSlice(id string, group, offset int) ([]discovery.HTTPStatusWrite, map[string]any) {
	const size = 8
	if h.WriteCount <= offset {
		return nil, nil
	}
	file, _ := routeLocation(h.Registration)
	var writes []discovery.HTTPStatusWrite
	seen := 0
	for _, w := range h.writes {
		if h.Previous[w.Status]+h.Current[w.Status] == 0 || !safeStatusWrite(w) {
			continue
		}
		seen++
		if seen <= offset {
			continue
		}
		if w.File == file {
			w.File = ""
		}
		writes = append(writes, w)
		if len(writes) == size && seen < h.WriteCount {
			return writes, map[string]any{"traffic_id": id, "write_group": group, "offset": seen}
		}
	}
	return writes, nil
}

type TrafficWritePage struct {
	ID           string                      `json:"traffic_id"`
	Scope        string                      `json:"scope"`
	Commit       string                      `json:"commit,omitempty"`
	Producer     string                      `json:"producer"`
	Operation    string                      `json:"operation"`
	Registration string                      `json:"registration"`
	Offset       int                         `json:"offset"`
	WriteCount   int                         `json:"possible_write_count"`
	Writes       []discovery.HTTPStatusWrite `json:"possible_writes"`
	Next         map[string]any              `json:"next_writes_arguments,omitempty"`
}

func (r *TrafficComparison) writePage(req mcp.TrafficComparisonRequest) (any, error) {
	if req.WriteGroup < 1 || req.WriteGroup > len(r.Results) || req.Offset >= r.Results[req.WriteGroup-1].WriteCount {
		return nil, fmt.Errorf("invalid status write page. Replay next_writes_arguments")
	}
	h := r.Results[req.WriteGroup-1]
	writes, next := h.writeSlice(r.ID, req.WriteGroup, req.Offset)
	return TrafficWritePage{ID: r.ID, Scope: r.Scope, Commit: r.Commit, Producer: h.Producer, Operation: h.Operation, Registration: h.Registration, Offset: req.Offset, WriteCount: h.WriteCount, Writes: writes, Next: next}, nil
}

// A focused query may select a control with no errors. Otherwise point
// at the failing registrations visible on this page, including 4xx.
func (r *TrafficComparison) selectPreflight(focused bool) {
	q := &TrafficPreflight{ExpectedBase: r.expectedBase, Limit: 1}
	seen := map[mcp.SourceLocation]bool{}
	for _, hit := range r.Results {
		if !focused {
			a, b := errorsByClass(hit.Previous)
			c, d := errorsByClass(hit.Current)
			if a+b+c+d == 0 {
				continue
			}
		}
		loc, valid := trafficLocation(hit.Registration)
		if !valid || seen[loc] {
			continue
		}
		seen[loc] = true
		if len(q.Locations) == mcp.MaxPreflightLocations {
			r.OmittedSites++
			continue
		}
		q.Locations = append(q.Locations, loc)
		q.Limit = max(q.Limit, min(hit.width, mcp.MaxPreflightResults))
	}
	if len(q.Locations) > 0 {
		r.Preflight = q
		if q.Limit > 1 {
			r.Unknowns = append(slices.Clone(r.Unknowns), "Shared registration. Match by operation and producer. Follow impact.next_offset if needed.")
		}
	}
}

func (t *TrafficTotals) count(r mcp.TrafficRow, hit TrafficMatch) {
	t.Records += r.Count
	t.ResponseCoverage.count(r, hit.StatusMatches[r.Status])
	if selector := hit.StatusMatches[r.Status]; selector != "" {
		t.Checked += r.Count
		if selector == "unlisted" {
			t.Unlisted += r.Count
		}
	}
	switch hit.Match {
	case "ambiguous":
		t.Ambiguous += r.Count
	case "unmatched":
		t.Unmatched += r.Count
		if hit.Watch != nil {
			t.BaselineOnly += r.Count
		}
	case "without_route":
		t.WithoutRoute += r.Count
	default:
		t.Matched += r.Count
		if hit.StaticCallers != nil && *hit.StaticCallers == 0 {
			t.WithoutStaticCaller += r.Count
			if r.Status/100 == 5 {
				t.ServerErrorsWithoutCaller += r.Count
			}
		}
	}
	switch r.Status / 100 {
	case 4:
		t.ClientErrors += r.Count
	case 5:
		t.ServerErrors += r.Count
		if _, ok := trafficLocation(hit.Registration); !ok {
			t.Unlocated += r.Count
		}
	}
}

func errorsByClass(counts map[int]int64) (client, server int64) {
	for status, n := range counts {
		switch status / 100 {
		case 4:
			client += n
		case 5:
			server += n
		}
	}
	return
}

func compareTraffic(report TrafficReport, rows []mcp.TrafficRow, split int) *TrafficComparison {
	r := &TrafficComparison{ID: uuid.NewString(), Scope: report.Scope, Commit: report.Commit, Base: report.Base}
	r.Unknowns = []string{
		"Logged counts only. Check equal windows, filters and sampling. Missing rows cannot establish recovery. Static callers are local code links. Deployment, sender and cause unverified.",
		"Totals span both inputs, even when filtered. Rows are zero-based per window. Pass this page's preflight_arguments to tessera_preflight.",
	}
	if report.Scope != "commit" && report.Commit == "" {
		r.Unknowns = append(r.Unknowns, "Input files can change after this snapshot. Recheck source locations.")
	}
	if report.Coverage.FilteredEntries > 0 || report.Coverage.InvalidSpecs > 0 {
		r.Unknowns = append(r.Unknowns, "Filtered entries or invalid contracts limit coverage.")
	}
	if report.BaselineOnly > 0 {
		r.Unknowns = append(r.Unknowns, "Baseline-only matches count as unmatched. Verify the deployed revision and use tessera_watch.")
	}
	for _, hit := range report.Results {
		c := TrafficChange{StaticCallers: hit.StaticCallers, width: hit.width, Match: hit.Match, Producer: hit.Producer, Operation: hit.Operation, Registration: hit.Registration, Candidates: hit.Candidates,
			BaseMatch: hit.BaseMatch, BaseRegistration: hit.BaseRegistration, Watch: hit.Watch, Previous: map[int]int64{}, Current: map[int]int64{}}
		c.ResponseCheck, c.SpecPath, c.statusMatches = hit.ResponseCheck, hit.SpecPath, hit.StatusMatches
		c.Collector = hit.Collector
		c.writes = hit.statusWrites
		for _, w := range c.writes {
			if hit.StatusCounts[w.Status] > 0 && safeStatusWrite(w) {
				c.WriteCount++
			}
		}
		for _, i := range hit.Rows {
			row := rows[i]
			if i < split {
				r.Previous.count(row, hit)
				c.PreviousRows = append(c.PreviousRows, i)
				c.Previous[row.Status] += row.Count
			} else {
				r.Current.count(row, hit)
				c.CurrentRows = append(c.CurrentRows, i-split)
				c.Current[row.Status] += row.Count
			}
		}
		switch {
		case len(c.Current) == 0:
			c.Presence = "previous_only"
		case len(c.Previous) == 0:
			c.Presence = "current_only"
		default:
			c.Presence = "both"
			r.Paired++
			// Identical raw labels without an identified operation are
			// insufficient to assign a change to an endpoint.
			if hit.Registration != "" || hit.Watch != nil {
				p4, p5 := errorsByClass(c.Previous)
				n4, n5 := errorsByClass(c.Current)
				if n4+p4 > 0 {
					diff := n4 - p4
					c.ClientDelta = &diff
				}
				if n5+p5 > 0 {
					diff := n5 - p5
					c.ServerDelta = &diff
				}
			}
		}
		r.Results = append(r.Results, c)
	}
	if r.Previous.Unlisted+r.Current.Unlisted > 0 {
		r.Unknowns = append(r.Unknowns, "Unlisted means no status selector matched in the local OpenAPI document. Check proxies and deployed versions.")
	}
	r.Total = len(r.Results)
	// Keep a disappearing 5xx group visible without treating it as a
	// negative delta. Preserve input order for equal counts.
	slices.SortStableFunc(r.Results, func(a, b TrafficChange) int {
		a4, a5 := errorsByClass(a.Current)
		ap4, ap5 := errorsByClass(a.Previous)
		b4, b5 := errorsByClass(b.Current)
		bp4, bp5 := errorsByClass(b.Previous)
		return cmp.Or(cmp.Compare(max(b5, bp5), max(a5, ap5)), cmp.Compare(b5, a5), cmp.Compare(max(b4, bp4), max(a4, ap4)), cmp.Compare(b4, a4))
	})
	return r
}
