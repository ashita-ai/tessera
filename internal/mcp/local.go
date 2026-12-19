package mcp

import (
	"context"
	"fmt"
	"io"

	"github.com/ashita-ai/tessera/internal/usage"
)

// LocalProject is bound at process startup. No MCP request can select a
// filesystem path, run a command, or substitute a Git ref for a listed pair.
type LocalProject interface {
	SourceOnly() bool
	HasServer() bool
	Preflight(ctx context.Context, request PreflightRequest) (any, error)
	Context(ctx context.Context, query string, limit, offset int) (any, error)
	RouteContext(ctx context.Context, req RouteContextRequest) (any, error)
	SQLContext(ctx context.Context, relation, column string, limit, offset int) (any, error)
	Traffic(ctx context.Context, rows []TrafficRow, compareBase bool) (any, error)
	CompareTraffic(ctx context.Context, req TrafficComparisonRequest) (any, error)
	Impact(ctx context.Context, file string, line, limit, offset int) (any, error)
	Investigate(ctx context.Context, request PlanRequest) (any, error)
	Repair(ctx context.Context, request RepairRequest) (any, error)
	Review(ctx context.Context, request ReviewRequest) (any, error)
	History(ctx context.Context, limit, offset int) (any, error)
	UncheckedRoutes(ctx context.Context, cursor string, limit, offset int) (any, error)
	Watch(ctx context.Context, request WatchRequest) (any, error)
}

const MaxPreflightLocations = 8
const MaxPreflightResults = 10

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

func aggregateRows(value any) []TrafficRow {
	raw, _ := value.([]any)
	rows := make([]TrafficRow, len(raw))
	for i, v := range raw {
		obj := v.(map[string]any)
		rows[i].Route, _ = obj["route"].(string)
		rows[i].Service, _ = obj["service"].(string)
		rows[i].Status = int(obj["status"].(float64))
		rows[i].Count = int64(obj["count"].(float64))
	}
	return rows
}

var trafficRows = map[string]any{
	"type": "array", "minItems": 1, "maxItems": 100,
	"description": "Grouped HTTP completions in one environment and time window. No raw logs or URLs. Alone, omit query/limit/offset. Add previous_traffic for a paged comparison. Pass server_errors.preflight_arguments to tessera_preflight for 5xx sites.",
	"items": schema(map[string]any{
		"service": textArg("Exact local producer if known."),
		"route":   textArg("Registered template including method, e.g. GET /books/{id}. Omit for records without a route."),
		"status":  map[string]any{"type": "integer", "minimum": 100, "maximum": 599},
		"count":   map[string]any{"type": "integer", "minimum": 1, "maximum": 2147483647},
	}, "status", "count"),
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

// ServeLocal exposes only repository tools over the initiating process's
// pipes. The database-backed HTTP server never receives a LocalProject.
func ServeLocal(ctx context.Context, r io.Reader, w io.Writer, project LocalProject, observe usage.Observer) error {
	if project == nil {
		return fmt.Errorf("missing local project")
	}
	return (&Server{local: project}).ServeStdio(ctx, r, w, observe)
}

func (s *Server) availableTools() []toolSpec {
	if s.local == nil {
		return tools
	}
	if s.local.SourceOnly() {
		source := []toolSpec{sourcePreflightTool}
		for _, spec := range localTools {
			if spec.Name == "tessera_context" || spec.Name == "tessera_impact" {
				source = append(source, spec)
			}
		}
		return append(source, sourcePlanTool)
	}
	return localTools
}

func localSchema(properties map[string]any, required ...string) map[string]any {
	properties["offset"] = offsetArg
	properties["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "Maximum items to show, default 5. Counts cover the full result."}
	return schema(properties, required...)
}

var preflightFile = textArg("Project-relative source or contract path. Forward slashes only. Keep any workspace prefix.")
var preflightLine = map[string]any{"type": "integer", "minimum": 1, "maximum": 2147483647, "description": "Optional 1-based physical line inside file. Requires file."}
var preflightLocations = map[string]any{
	"type": "array", "minItems": 1, "maxItems": MaxPreflightLocations,
	"items":       schema(map[string]any{"file": preflightFile, "line": preflightLine}, "file"),
	"description": "Check several distinct locations together, e.g. a caller, handler and control. Use instead of file and line. Results follow input order. Each location has its own limit.",
}

var sourcePreflightTool = toolSpec{
	Name:        "tessera_preflight",
	Description: "Start here for a one-call local preflight. Pass file (and optional line) or locations to trace handlers, contracts and callers, or omit both for a project overview. Static evidence only. No Git comparison or live traffic.",
	InputSchema: schema(map[string]any{
		"locations": preflightLocations,
		"file":      preflightFile,
		"line":      preflightLine,
		"limit":     map[string]any{"type": "integer", "minimum": 1, "maximum": MaxPreflightResults, "description": "Maximum items to show, default 5."},
	}),
}

var expectedBaseArg = textArg("Optional full Git SHA to check against base_commit. Rejects a different baseline. Does not select a revision or pin working files.")

var localTools = []toolSpec{
	{Name: "tessera_preflight", Description: "Start here for a one-call coding-agent preflight. Pass watch_targets entries to tessera_watch. A batch can suggest a control from another requested location. Pass file (and optional line) or locations to trace handlers, contracts, callers and matching tracked diff findings together. Omit both to review tracked changes, or on a clean checkout to inspect recent findings. Static evidence only.", InputSchema: schema(map[string]any{
		"expected_base": expectedBaseArg,
		"locations":     preflightLocations,
		"file":          preflightFile,
		"line":          preflightLine,
		"commit":        textArg("Optional full head_commit returned by tessera_history or tessera_preflight in this session. Compares that commit to its first parent."),
		"freeze":        map[string]any{"type": "boolean", "description": "Use the compatibility freeze gate. Missing HTTP registrations, removed or newly optional Go response keys, literal JSON type changes, Go JSON advisories and incomplete comparisons also fail. Pins the working tree baseline on first use for this session."},
		"limit":         map[string]any{"type": "integer", "minimum": 1, "maximum": MaxPreflightResults, "description": "Maximum items to show, default 5."},
	})},
	{Name: "tessera_context", Description: "Before editing, locate callers, handlers and API files by service, file, operation, generated Python SDK method, Java message or opcode, or Axum path. Trace SQL with relation and optional column, or compare aggregate request logs with traffic. No live queries.", InputSchema: localSchema(map[string]any{
		"relation": textArg("SQL table or schema.table in local source. A bare name searches all schemas. Use only with column, limit and offset."),
		"column":   textArg("SQL column within relation. Distinguish named references, wildcards and positional inserts."),
		"traffic":  trafficRows,
		"previous_traffic": map[string]any{"type": "array", "minItems": 1, "maxItems": 100, "items": trafficRows["items"],
			"description": "Earlier counts paired with traffic. Use equal windows, environment, logging filters and service labels. Compares logged counts only."},
		"write_group":    map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "Replay next_writes_arguments for the next status sites of one traffic group."},
		"route_coverage": map[string]any{"type": "string", "enum": []string{"all", "matched", "unmatched", "outside", "unverified"}, "description": "One row per local HTTP registration. Unmatched combines routes outside OpenAPI and unverified comparisons. Use only with query, caller_check, limit and offset."},
		"caller_check":   map[string]any{"type": "string", "enum": []string{"missing", "present"}, "description": "With route_coverage or two traffic windows, filter by local static caller sites. Sender identity remains unknown."},
		"response_check": map[string]any{"type": "string", "enum": []string{"unlisted", "unverified", "listed", "unchecked", "fallback"}, "description": "Two windows only. Filter by OpenAPI status coverage. Unchecked includes missing routes. Unverified requires a matched route. Fallback finds range or default selectors. Unlisted finds exceptions."},
		"traffic_id":     textArg("Page the last comparison in this session without resending counts. Optionally filter by query."),
		"compare_base":   flagArg("With traffic and a pinned --head, check unmatched templates against the Git base and return watch arguments for unique baseline matches."),
		"query":          map[string]any{"type": "string", "description": "Case-insensitive substring, e.g. GET /books, services/catalog or opcode 7. Omit for a project overview."},
	})},
	{Name: "tessera_review", Description: "After editing, review tracked contract, Go JSON and HTTP route changes. Read the decision, evidence and coverage. Pass watch_arguments directly to tessera_watch when available. Keep the same session. No untracked files or live traffic. Omit commit for the configured comparison.", InputSchema: localSchema(map[string]any{
		"expected_base":   expectedBaseArg,
		"freeze":          map[string]any{"type": "boolean", "description": "Use the compatibility freeze gate. Missing HTTP registrations, removed or newly optional Go response keys, literal JSON type changes, Go JSON advisories and incomplete comparisons also fail. Pins the working tree baseline on first use for this session. Listed commit pairs remain independent."},
		"expected_review": textArg("Pass the previous review_id to reject changed findings, evidence or gate. For pagination reuse next_arguments. Restart on mismatch."),
		"finding_id":      textArg("Use findings[].id or breaking_rules[].finding_id from the previous review to page through its evidence or partial_review hints with limit and offset. Repeat the original commit selection."),
		"commit":          map[string]any{"type": "string", "description": "Optional full head_commit returned by tessera_history or tessera_preflight in this session. Compares that commit to its first parent."},
	})},
	{
		Name:        "tessera_history",
		Description: "Find contract edits, Go JSON risks, changed response keys and missing HTTP registrations in up to 100 first-parent pairs. Strict Go reader checks cover the edited package here. Replay for importing packages. Offset zero without a route_cursor refreshes history. Pass a head_commit as commit to tessera_review and example.finding_id as finding_id for details. partial_hint_count flags provisional leads. Use unchecked_routes.next_arguments for pending candidates or route_search.audit_arguments to check pairs outside the filter.",
		InputSchema: localSchema(map[string]any{
			"route_cursor": textArg("Use a cursor from unchecked_routes, route_search.audit_arguments or route_audit in this session. Pass each preflight_arguments item to tessera_preflight."),
		}),
	},
	{Name: "tessera_watch", Description: "Check one exact operation against tracked changes. Returns static caller locations, a suggested check, a reusable rule and a simulated notification. Optional control_operation tests an expected unaffected neighbor. Never writes files, subscribes or delivers.", InputSchema: schema(map[string]any{
		"expected_base":     expectedBaseArg,
		"expected_head":     textArg("Assert a full head_commit SHA or working_tree. This checks the configured target or selected history commit. It cannot detect edits within the working tree."),
		"service":           textArg("Exact producer from tessera_context or watch_arguments.service on an impact or review finding."),
		"operation":         textArg("Exact operation key, for example GET /books or shop.Cart/GetCart."),
		"control_operation": textArg("A different operation on the same provider expected to remain unaffected. Excluded from the exported rule and message."),
		"mode":              map[string]any{"type": "string", "enum": []string{"any", "breaking", "source"}, "default": "any", "description": "any covers detected changes and hints, breaking covers spec breaks and missing registrations, source also includes all edits to the registration file."},
		"destination":       textArg("Optional team name for the draft, e.g. checkout. Defaults to preview. Never pass a URL."),
		"spec_path":         textArg("Exact scanned spec_path for the target if multiple interfaces expose the same key."),
		"commit":            textArg("Optional full head_commit previously returned by tessera_history or tessera_preflight. Defaults to the configured comparison."),
	}, "service", "operation")},
	{Name: "tessera_impact", Description: "Before editing a file or line, trace registered handlers, source calls and API definitions to operations and callers. Follow imported client invocations from JavaScript, TypeScript and Vue. Keep client_calls separate from possible JSON reads through fetch and simple TanStack Query callbacks. Trace Go response keys to maps, struct fields and encoders. Trace OpenAPI components via reference_lines. Sibling file matches are unverified. Check conflicting declarations and Python dictionary writes against documented response keys. Static scope only. No match does not imply safety.", InputSchema: localSchema(map[string]any{
		"file": textArg("Exact project-relative source or contract path from tessera_context. Keep any workspace prefix. Forward slashes only."),
		"line": map[string]any{"type": "integer", "minimum": 1, "maximum": 2147483647, "description": "Optional 1-based physical line. Matches direct registration and caller locations, supported Go and Python handler bodies and explicit OpenAPI, Protobuf RPC and GraphQL root field declarations."},
	}, "file")},
	{Name: "tessera_repair", Description: "Get a short repair plan for tracked edits. After editing, repeat with recheck_arguments to compare all finding IDs. Static evidence only. No edits or test execution.", InputSchema: schema(map[string]any{
		"expected_base":   expectedBaseArg,
		"commit":          textArg("Full head_commit already listed by history. Otherwise use the configured comparison."),
		"expected_review": textArg("Require this review_id before drilling into a specific finding."),
		"finding_id":      textArg("Focus on one current finding. Gate and counts remain repository-wide."),
		"tests":           map[string]any{"type": "boolean", "description": "Find tracked HTTP tests and possible base enum decoders. Multi-task results show the first of each per task. Pass finding_id for selectors and alternatives."},
		"since":           textArg("One of the two most recent repair review_id values in this session. Keep the same baseline and freeze policy."),
		"freeze":          map[string]any{"type": "boolean", "description": "Use the same strict gate as tessera_review with freeze."},
		"limit":           map[string]any{"type": "integer", "minimum": 1, "maximum": 10, "description": "Maximum tasks to return. Defaults to 3."},
	})},
	planTool(true),
}

var sourcePlanTool = planTool(false)

func planTool(git bool) toolSpec {
	args := map[string]any{
		"change":        map[string]any{"type": "string", "enum": []string{"change_operation", "remove_operation", "remove_response_field", "rename_response_field", "require_request_field", "change_message_field"}},
		"field":         textArg("Top-level JSON key or Protobuf field on a Kafka topic. Use the old name. Omit operation and query to search by field."),
		"operation":     textArg("Exact operation key, e.g. GET /books/{id}."),
		"query":         textArg("Instead of operation, words from the route or handler. Returns choices only."),
		"service":       textArg("Exact producer, required if the operation has multiple owners."),
		"expected_plan": textArg("Require the same plan_id when paging."),
	}
	description := "Before editing, trace an intended change to callers and field evidence. Use operation for an exact plan or query for candidates. With --server, check conditions and pass preview_arguments to tessera_preview_operation. No edits or compatibility verdict."
	if git {
		args["expected_base"] = expectedBaseArg
		args["history"] = flagArg("Include recent Git edits to the exact operation's source lines when available.")
		description += " Includes tracked HTTP test candidates and rollout checks."
	}
	return toolSpec{Name: "tessera_plan", Description: description, InputSchema: localSchema(args, "change")}
}

func (s *Server) callLocal(ctx context.Context, name string, args map[string]any) (any, error) {
	limit := 5
	if n, ok := args["limit"].(float64); ok {
		limit = int(n)
	}
	offset, _ := args["offset"].(float64)
	expectedBase, _ := args["expected_base"].(string)
	switch name {
	case "tessera_plan":
		str := func(k string) string { v, _ := args[k].(string); return v }
		history, _ := args["history"].(bool)
		return s.local.Investigate(ctx, PlanRequest{
			History: history,
			Change:  str("change"), Field: str("field"), Operation: str("operation"), Service: str("service"), Query: str("query"),
			ExpectedBase: expectedBase, ExpectedPlan: str("expected_plan"), Limit: limit, Offset: int(offset),
		})
	case "tessera_preflight":
		file, _ := args["file"].(string)
		line, _ := args["line"].(float64)
		commit, _ := args["commit"].(string)
		freeze, _ := args["freeze"].(bool)
		req := PreflightRequest{ExpectedBase: expectedBase, File: file, Line: int(line), Commit: commit, Freeze: freeze, Limit: limit}
		locations, _ := args["locations"].([]any)
		for _, raw := range locations {
			loc := raw.(map[string]any)
			n, _ := loc["line"].(float64)
			req.Locations = append(req.Locations, SourceLocation{File: loc["file"].(string), Line: int(n)})
		}
		return s.local.Preflight(ctx, req)
	case "tessera_context":
		if args["relation"] != nil || args["column"] != nil {
			for key := range args {
				switch key {
				case "relation", "column", "limit", "offset":
				default:
					return nil, fmt.Errorf("use relation only with column, limit and offset")
				}
			}
			relation, _ := args["relation"].(string)
			column, _ := args["column"].(string)
			return s.local.SQLContext(ctx, relation, column, limit, int(offset))
		}
		compare, hasCompare := args["compare_base"].(bool)
		query, _ := args["query"].(string)
		id, _ := args["traffic_id"].(string)
		responseCheck, _ := args["response_check"].(string)
		callerCheck, _ := args["caller_check"].(string)
		if coverage, ok := args["route_coverage"].(string); ok {
			for key := range args {
				switch key {
				case "route_coverage", "caller_check", "query", "limit", "offset":
				default:
					return nil, fmt.Errorf("use route_coverage only with query, caller_check, limit and offset")
				}
			}
			return s.local.RouteContext(ctx, RouteContextRequest{Coverage: coverage, CallerCheck: callerCheck, Query: query, Limit: limit, Offset: int(offset)})
		}
		if group, ok := args["write_group"].(float64); ok {
			if id == "" || len(args) != 3 || args["offset"] == nil {
				return nil, fmt.Errorf("replay next_writes_arguments with only traffic_id, write_group and offset")
			}
			return s.local.CompareTraffic(ctx, TrafficComparisonRequest{ID: id, WriteGroup: int(group), Limit: limit, Offset: int(offset)})
		}
		if id != "" || args["previous_traffic"] != nil {
			if id != "" && (hasCompare || args["traffic"] != nil || args["previous_traffic"] != nil) {
				return nil, fmt.Errorf("use traffic_id without traffic, previous_traffic or compare_base")
			}
			if id == "" && (args["traffic"] == nil || offset != 0) {
				return nil, fmt.Errorf("supply traffic with previous_traffic and use the returned traffic_id to continue")
			}
			return s.local.CompareTraffic(ctx, TrafficComparisonRequest{ID: id, ResponseCheck: responseCheck, CallerCheck: callerCheck, Query: query, Limit: limit, Offset: int(offset),
				CompareBase: compare, Previous: aggregateRows(args["previous_traffic"]), Current: aggregateRows(args["traffic"])})
		}
		if callerCheck != "" {
			return nil, fmt.Errorf("caller_check requires route_coverage, both traffic windows or traffic_id")
		}
		if responseCheck != "" {
			return nil, fmt.Errorf("response_check requires both traffic windows or traffic_id")
		}
		if raw, ok := args["traffic"].([]any); ok {
			if len(args) > 2 || len(args) == 2 && !hasCompare {
				return nil, fmt.Errorf("omit query, limit and offset when passing traffic")
			}
			return s.local.Traffic(ctx, aggregateRows(raw), compare)
		}
		if hasCompare {
			return nil, fmt.Errorf("compare_base requires traffic")
		}
		return s.local.Context(ctx, query, limit, int(offset))
	case "tessera_impact":
		file, _ := args["file"].(string)
		line, _ := args["line"].(float64)
		return s.local.Impact(ctx, file, int(line), limit, int(offset))
	case "tessera_repair":
		tests, _ := args["tests"].(bool)
		str := func(key string) string { v, _ := args[key].(string); return v }
		freeze, _ := args["freeze"].(bool)
		if _, ok := args["limit"]; !ok {
			limit = 3
		}
		return s.local.Repair(ctx, RepairRequest{Tests: tests, ExpectedBase: expectedBase, ExpectedReview: str("expected_review"), Commit: str("commit"), Since: str("since"), FindingID: str("finding_id"), Freeze: freeze, Limit: limit})
	case "tessera_review":
		commit, _ := args["commit"].(string)
		id, _ := args["finding_id"].(string)
		freeze, _ := args["freeze"].(bool)
		expectedReview, _ := args["expected_review"].(string)
		return s.local.Review(ctx, ReviewRequest{Commit: commit, ExpectedBase: expectedBase, ExpectedReview: expectedReview, FindingID: id, Limit: limit, Offset: int(offset), Freeze: freeze})
	case "tessera_watch":
		str := func(key string) string { v, _ := args[key].(string); return v }
		return s.local.Watch(ctx, WatchRequest{ExpectedBase: expectedBase, ExpectedHead: str("expected_head"), Service: str("service"), Operation: str("operation"), ControlOperation: str("control_operation"), Mode: str("mode"), Destination: str("destination"), SpecPath: str("spec_path"), Commit: str("commit")})
	case "tessera_history":
		if cursor, ok := args["route_cursor"].(string); ok {
			return s.local.UncheckedRoutes(ctx, cursor, limit, int(offset))
		}
		return s.local.History(ctx, limit, int(offset))
	}
	return nil, fmt.Errorf("unknown local tool %q", name)
}
