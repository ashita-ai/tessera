package localreview

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/mcp"
)

// TrafficReport accounts for the supplied records, including missing route
// labels. Counts are never persisted as telemetry or used by the review gate.
type TrafficReport struct {
	WithoutStaticCaller       int64            `json:"without_static_caller,omitempty"`
	ServerErrorsWithoutCaller int64            `json:"5xx_without_static_caller,omitempty"`
	ResponseCoverage          ResponseCoverage `json:"response_coverage"`
	ServerErrors              *TrafficErrors   `json:"server_errors,omitempty"`
	Base                      string           `json:"base_commit,omitempty"`
	BaselineOnly              int64            `json:"baseline_only,omitempty"`
	Scope                     string           `json:"scope"`
	Commit                    string           `json:"commit,omitempty"`
	Coverage                  ContextCoverage  `json:"coverage"`
	Records                   int64            `json:"records"`
	Matched                   int64            `json:"matched"`
	Ambiguous                 int64            `json:"ambiguous"`
	Unmatched                 int64            `json:"unmatched"`
	WithoutRoute              int64            `json:"without_route"`
	Results                   []TrafficMatch   `json:"results"`
	Unknowns                  []string         `json:"unknowns"`
}

type TrafficPreflight struct {
	Locations    []mcp.SourceLocation `json:"locations"`
	ExpectedBase string               `json:"expected_base,omitempty"`
	Limit        int                  `json:"limit"`
}

// Add a distinct registration to a bounded page. A single location may
// register several operations. Include enough results to disambiguate them.
func (q *TrafficPreflight) addRegistration(seen map[mcp.SourceLocation]bool, registration string, width int) (omitted bool) {
	loc, valid := trafficLocation(registration)
	if !valid || seen[loc] {
		return false
	}
	seen[loc] = true
	if len(q.Locations) == mcp.MaxPreflightLocations {
		return true
	}
	q.Locations = append(q.Locations, loc)
	q.Limit = max(q.Limit, min(width, mcp.MaxPreflightResults))
	return false
}

type TrafficErrors struct {
	Records   int64             `json:"records"`
	Unlocated int64             `json:"unlocated_records"`
	Omitted   int               `json:"omitted_locations,omitempty"`
	Preflight *TrafficPreflight `json:"preflight_arguments,omitempty"`
}

func trafficLocation(registration string) (mcp.SourceLocation, bool) {
	file, line := routeLocation(registration)
	return mcp.SourceLocation{File: file, Line: line}, validImpactFile(file) && line >= 1 && line <= 2147483647
}

// Only use coordinates already found in the candidate tree. A row can
// identify a registration without identifying the cause of an error.
func (r *TrafficReport) collectServerErrors(widths map[string]int) {
	var group TrafficErrors
	counts := map[mcp.SourceLocation]int64{}
	var sites []mcp.SourceLocation
	for _, hit := range r.Results {
		var count int64
		for code, n := range hit.StatusCounts {
			if code >= 500 && code < 600 {
				count += n
			}
		}
		if count == 0 {
			continue
		}
		group.Records += count
		loc, ok := trafficLocation(hit.Registration)
		if !ok {
			group.Unlocated += count
			continue
		}
		if counts[loc] == 0 {
			sites = append(sites, loc)
		}
		counts[loc] += count
	}
	if group.Records == 0 {
		return
	}
	r.ServerErrors = &group
	if len(sites) > 0 {
		slices.SortStableFunc(sites, func(a, b mcp.SourceLocation) int {
			return cmp.Compare(counts[b], counts[a])
		})
		n := min(mcp.MaxPreflightLocations, len(sites))
		group.Omitted = len(sites) - n
		// Several routes can share a registration, including operations
		// with no supplied errors that sort before the failing ones.
		limit := 1
		for _, loc := range sites[:n] {
			limit = max(limit, widths[fmt.Sprintf("%s:%d", loc.File, loc.Line)])
		}
		if limit > 1 {
			r.Unknowns = append(r.Unknowns, "Multiple operations share a registration line. Match each 5xx result by producer and operation. If impact.next_offset is present, continue with tessera_impact using that file, line and offset.")
		}
		group.Preflight = &TrafficPreflight{Locations: sites[:n], Limit: min(limit, mcp.MaxPreflightResults)}
		r.Unknowns = append(r.Unknowns, "Check 5xx registrations with tessera_preflight in this session. Counts order the locations. A static match cannot establish cause or a healthy control.")
	}
}

type TrafficMatch struct {
	StaticCallers    *int `json:"static_callers,omitempty"`
	responseCodes    []string
	ResponseCheck    string         `json:"response_check,omitempty"`
	StatusMatches    map[int]string `json:"status_matches,omitempty"`
	statusWrites     []discovery.HTTPStatusWrite
	width            int
	BaseMatch        string          `json:"base_match,omitempty"`
	BaseRegistration string          `json:"base_registration,omitempty"`
	Watch            *WatchArguments `json:"watch_arguments,omitempty"`
	Rows             []int           `json:"rows"`
	StatusCounts     map[int]int64   `json:"status_counts"`
	Match            string          `json:"match"`
	Candidates       int             `json:"candidates,omitempty"`
	Producer         string          `json:"producer,omitempty"`
	Operation        string          `json:"operation,omitempty"`
	Registration     string          `json:"registration,omitempty"`
	Collector        *CollectorHints `json:"possible_otlp_exports,omitempty"`
	Handler          string          `json:"handler,omitempty"`
	SpecPath         string          `json:"spec_path,omitempty"`
}

// A log row can match a handler with no usable contract. Do not treat
// this as a documented response or as evidence of drift.
func (m *TrafficMatch) checkResponse(code int) {
	if m.Registration == "" {
		return
	}
	if len(m.responseCodes) == 0 {
		m.ResponseCheck = "unverified"
		return
	}
	if m.StatusMatches == nil {
		m.StatusMatches = map[int]string{}
		m.ResponseCheck = "listed"
	}
	if m.StatusMatches[code] != "" {
		return
	}
	for _, key := range []string{strconv.Itoa(code), strconv.Itoa(code/100) + "XX", "default"} {
		if slices.Contains(m.responseCodes, key) {
			m.StatusMatches[code] = key
			return
		}
	}
	m.ResponseCheck = "unlisted"
	m.StatusMatches[code] = "unlisted"
}

var logTemplate = regexp.MustCompile(`^(GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS|TRACE|QUERY|CONNECT) /[a-zA-Z0-9_./:@{}~-]*$`)

func (p *Project) Traffic(ctx context.Context, rows []mcp.TrafficRow, compareBase bool) (any, error) {
	return p.trafficReport(ctx, rows, compareBase, 0)
}

func (p *Project) trafficReport(ctx context.Context, rows []mcp.TrafficRow, compareBase bool, split int) (TrafficReport, error) {
	if compareBase && (p.SourceOnly() || p.head == "" || p.base == "") {
		return TrafficReport{}, fmt.Errorf("compare_base requires a Git project started with --head")
	}
	for i, r := range rows {
		if r.Service != "" && !contextName.MatchString(r.Service) || len(r.Service) > 256 ||
			r.Route != "" && (!logTemplate.MatchString(r.Route) || strings.Contains(r.Route, "//") || !safeContextHit(ContextHit{Producer: "local", Operation: r.Route})) {
			window, row := "traffic", i-split
			if i < split {
				window, row = "previous_traffic", i
			}
			return TrafficReport{}, fmt.Errorf("%s[%d] requires a service name and a method plus registered path template when provided. Omit the route if unavailable. Exclude URLs, arguments and personal data", window, row)
		}
	}
	report, err := p.matchTrafficSnapshot(ctx, rows, split > 0)
	if err != nil {
		return TrafficReport{}, err
	}
	if report.ServerErrors != nil && report.ServerErrors.Preflight != nil && p.pinnedTarget(p.head) && !p.SourceOnly() {
		report.ServerErrors.Preflight.ExpectedBase = p.base
	}
	if !compareBase {
		return report, nil
	}
	report.Base = p.base
	if report.Unmatched == 0 {
		return report, nil
	}
	baseline := Project{dir: p.dir, head: p.base}
	before, err := baseline.localContext(ctx)
	if err != nil {
		return TrafficReport{}, err
	}
	previous := matchTraffic(before.base, rows)
	// Both reports group the same input in first-occurrence order.
	for i, old := range previous.Results {
		hit := &report.Results[i]
		if hit.Match != "unmatched" {
			continue
		}
		hit.BaseMatch = old.Match
		if old.Registration == "" {
			continue
		}
		hit.BaseRegistration = old.Registration
		hit.Watch = &WatchArguments{ExpectedBase: p.base, ExpectedHead: p.head, Service: old.Producer, Operation: old.Operation, SpecPath: old.SpecPath}
		for _, n := range hit.StatusCounts {
			report.BaselineOnly += n
		}
	}
	if report.BaselineOnly > 0 {
		report.Unknowns = append(report.Unknowns, "Baseline-only records are included in unmatched. Run tessera_watch and verify the deployed revision before inferring removal.")
	}
	return report, nil
}

// Compare against one checkout. Pinned projects already collect the
// handler spans. For mutable sources inspect only the matched locations
// with errors during this scan, without caching their files.
func (p *Project) matchTrafficSnapshot(ctx context.Context, rows []mcp.TrafficRow, evidence bool) (TrafficReport, error) {
	if !evidence {
		idx, err := p.localContext(ctx)
		if err != nil {
			return TrafficReport{}, err
		}
		return matchTraffic(idx.base, rows), nil
	}
	var report TrafficReport
	var sites map[string][]discovery.HTTPStatusWrite
	if p.pinnedTarget(p.head) {
		idx := p.sourceIndexes
		if idx.pinnedContext == nil || idx.impact == nil {
			var err error
			idx, err = p.scanIndexes(ctx, nil)
			if err != nil {
				return TrafficReport{}, err
			}
		}
		report = matchTraffic(idx.pinnedContext.base, rows)
		sites = idx.impact.statusWrites
	} else {
		err := p.scanProject(ctx, func(tree fs.FS, found *discovery.AutoDetectResult) {
			report = matchTraffic(p.buildContext(tree, found).base, rows)
			var locations []string
			for _, hit := range report.Results {
				if a, b := errorsByClass(hit.StatusCounts); a+b > 0 && hit.Registration != "" {
					locations = append(locations, hit.Registration)
				}
			}
			_, _, sites = discovery.RouteStatusWrites(tree, locations)
		})
		if err != nil {
			return TrafficReport{}, err
		}
	}
	for i := range report.Results {
		h := &report.Results[i]
		h.statusWrites = sites[h.Registration]
	}
	return report, nil
}

type routeIdentity struct{ producer, operation, registration string }

func matchTraffic(source CheckoutContext, rows []mcp.TrafficRow) TrafficReport {
	result := TrafficReport{Scope: source.Scope, Commit: source.Commit, Coverage: source.Coverage, Unknowns: []string{
		"Counts reflect supplied log records only. Sampling, omitted successes and duplicates can skew rates. The deployed revision and caller are unverified.",
		"Rows are zero-based input indices. Only local registrations are compared. Check unmatched and ambiguous patterns before attributing traffic.",
	}}
	if source.Scope == "working_tree" {
		result.Unknowns = append(result.Unknowns, "Working files may include untracked changes.")
	}
	if source.Coverage.FilteredEntries > 0 || source.Coverage.InvalidSpecs > 0 {
		result.Unknowns = append(result.Unknowns, "Filtered entries or invalid contracts limit coverage.")
	}
	// Deduplicate repeated caller hits without combining different producers,
	// routes or source locations. Never infer an endpoint from a concrete ID.
	index := map[string]map[routeIdentity]ContextHit{}
	widths := map[string]int{}
	callers := map[routeIdentity]map[string]bool{}
	for _, hit := range source.Results {
		if hit.Registration == "" {
			continue
		}
		id := hit.routeID()
		shape := discovery.NamedRouteShape(id.operation)
		if index[shape] == nil {
			index[shape] = map[routeIdentity]ContextHit{}
		}
		if _, seen := index[shape][id]; !seen {
			widths[hit.Registration]++
		}
		index[shape][id] = hit
		// Only count calls bound to this registration. A service-wide
		// declaration, generated SDK or a duplicate spec cannot identify it.
		if hit.localHTTPCaller() {
			if callers[id] == nil {
				callers[id] = map[string]bool{}
			}
			callers[id][hit.Consumer] = true
		}
	}
	groups := map[reviewOperation]int{}
	for i, row := range rows {
		result.Records += row.Count
		key := reviewOperation{row.Service, row.Route}
		n, ok := groups[key]
		if !ok {
			n = len(result.Results)
			groups[key] = n
			m := TrafficMatch{Match: "unmatched", StatusCounts: map[int]int64{}}
			var candidate ContextHit
			for id, hit := range index[discovery.NamedRouteShape(row.Route)] {
				if row.Service == "" || row.Service == id.producer {
					candidate = hit
					m.Candidates++
				}
			}
			switch {
			case row.Route == "":
				m.Match = "without_route"
			case m.Candidates > 1:
				m.Match = "ambiguous"
			case m.Candidates == 1:
				m.Match = "exact"
				if candidate.Operation != row.Route && candidate.Route != row.Route {
					m.Match = "parameter_shape"
				}
				m.Producer, m.Operation, m.Registration = candidate.Producer, candidate.Operation, candidate.Registration
				m.width = widths[m.Registration]
				m.Collector = candidate.Collector.sample(nil)
				m.Handler, m.SpecPath = candidate.Handler, candidate.SpecPath
				id := candidate.routeID()
				m.responseCodes = source.responseCodes[id]
				n := len(callers[id])
				m.StaticCallers = &n
				m.Candidates = 0
			}
			result.Results = append(result.Results, m)
		}
		m := &result.Results[n]
		m.Rows = append(m.Rows, i)
		m.StatusCounts[row.Status] += row.Count
		m.checkResponse(row.Status)
		result.ResponseCoverage.count(row, m.StatusMatches[row.Status])
		switch m.Match {
		case "without_route":
			result.WithoutRoute += row.Count
		case "ambiguous":
			result.Ambiguous += row.Count
		case "unmatched":
			result.Unmatched += row.Count
		default:
			result.Matched += row.Count
			if m.StaticCallers != nil && *m.StaticCallers == 0 {
				result.WithoutStaticCaller += row.Count
				if row.Status/100 == 5 {
					result.ServerErrorsWithoutCaller += row.Count
				}
			}
		}
	}
	if result.WithoutStaticCaller > 0 {
		result.Unknowns = append(result.Unknowns, "Matched records without a local static caller can come from external or undiscovered clients. Static callers do not identify the sender.")
	}
	result.collectServerErrors(widths)
	return result
}
