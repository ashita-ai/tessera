package localreview

const (
	MaxPreflightLocations = 8
	MaxPreflightResults   = 10
)

// TrafficRow is an aggregate from request completion logs. Never accept
// payloads, identities, URLs or arbitrary telemetry attributes.
type TrafficRow struct {
	Route   string
	Service string
	Status  int
	Count   int64
}

type RouteContextRequest struct {
	Coverage    string `json:"route_coverage"`
	CallerCheck string `json:"caller_check,omitempty"`
	Query       string `json:"query,omitempty"`
	Limit       int    `json:"limit,omitempty"`
	Offset      int    `json:"offset,omitempty"`
}

type TrafficComparisonRequest struct {
	CallerCheck       string
	Previous, Current []TrafficRow
	ResponseCheck     string
	WriteGroup        int
	CompareBase       bool
	ID, Query         string
	Limit, Offset     int
}

type SourceLocation struct {
	File string `json:"file"`
	Line int    `json:"line,omitempty"`
}

// PlanRequest describes an intended edit. It never identifies a revision
// to check out, a working file to mutate or a command to execute.
type PlanRequest struct {
	History                                  bool
	Change, Field, Operation, Service, Query string
	ExpectedBase, ExpectedPlan               string
	Limit, Offset                            int
}

// PreflightRequest scopes a one-call local preflight check.
type PreflightRequest struct {
	Locations    []SourceLocation
	ExpectedBase string
	File         string
	Line         int
	Commit       string
	Freeze       bool
	Limit        int
}

// ReviewRequest selects a page of one local comparison.
type ReviewRequest struct {
	Commit         string `json:"commit,omitempty"`
	ExpectedBase   string `json:"expected_base,omitempty"`
	ExpectedReview string `json:"expected_review,omitempty"`
	FindingID      string `json:"finding_id,omitempty"`
	Limit          int    `json:"limit"`
	Offset         int    `json:"offset"`
	Freeze         bool   `json:"freeze,omitempty"`
}

// RepairRequest selects a short action list and an optional prior session review.
type RepairRequest struct {
	Tests          bool   `json:"tests,omitempty"`
	Commit         string `json:"commit,omitempty"`
	ExpectedBase   string `json:"expected_base,omitempty"`
	ExpectedReview string `json:"expected_review,omitempty"`
	FindingID      string `json:"finding_id,omitempty"`
	Since          string `json:"since,omitempty"`
	Freeze         bool   `json:"freeze,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

// WatchRequest identifies operations within a startup-bound project.
// SpecPath can only disambiguate files already present in the scan.
type WatchRequest struct {
	ExpectedBase, ExpectedHead                                                string
	Service, Operation, ControlOperation, Mode, Destination, SpecPath, Commit string
}
