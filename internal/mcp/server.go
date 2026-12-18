package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/topology"
	"github.com/ashita-ai/tessera/internal/usage"
)

// Server exposes Tessera's service map, blast-radius, contract checking, and drift
// analysis via the Model Context Protocol (JSON-RPC 2.0 over stdio or HTTP).
type Server struct {
	local       LocalProject
	store       store.Store
	coordinator *coordinator.Coordinator
	drift       *topology.DriftAnalyzer
}

// NewServer constructs an MCP server wired to Tessera's core services.
func NewServer(st store.Store, coord *coordinator.Coordinator, zombieWindow time.Duration) *Server {
	return &Server{
		store:       st,
		coordinator: coord,
		drift:       topology.NewDriftAnalyzer(st, zombieWindow).WithContractKeysOnly(),
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

type toolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations map[string]bool `json:"annotations,omitempty"`
}

const protocolVersion = "2025-11-25"

func supportedVersion(v string) bool {
	return v == protocolVersion || v == "2025-06-18" || v == "2024-11-05"
}

func decodeRequest(r io.Reader, req *rpcRequest) bool {
	d := json.NewDecoder(r)
	d.UseNumber() // Echo numeric request IDs exactly, even above 2^53.
	return d.Decode(req) == nil && d.Decode(new(any)) == io.EOF
}

// ServeStdio runs the MCP JSON-RPC server over stdin/stdout (newline-delimited JSON).
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer, observe usage.Observer) error {
	client := "other"
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	enc := json.NewEncoder(w)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if !decodeRequest(strings.NewReader(line), &req) {
			if err := enc.Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}}); err != nil {
				return err
			}
			continue
		}
		start := time.Now()
		resp := s.Handle(ctx, req)
		if resp != nil {
			if observe != nil && req.ID != nil && req.JSONRPC == "2.0" {
				switch req.Method {
				case "initialize":
					client = clientLabel(req.Params)
				case "tools/call":
					s.measure(client, req, resp, time.Since(start), observe)
				}
			}
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

// ServeHTTP exposes MCP over HTTP JSON-RPC (POST /mcp).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.local != nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Never let a wildcard CORS policy grant browser origins access to
	// service and contract data. Explicitly configured origins are valid.
	if origins := r.Header.Values("Origin"); len(origins) > 0 {
		scheme := "http://"
		if r.TLS != nil {
			scheme = "https://"
		}
		configured := w.Header().Get("Access-Control-Allow-Origin")
		if len(origins) != 1 || origins[0] != scheme+r.Host && (configured == "" || configured == "*" || origins[0] != configured) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
	}
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && !supportedVersion(v) {
		http.Error(w, "unsupported MCP protocol version", http.StatusBadRequest)
		return
	}
	var req rpcRequest
	if !decodeRequest(http.MaxBytesReader(w, r.Body, 8*1024*1024), &req) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "invalid json"}})
		return
	}
	resp := s.Handle(r.Context(), req)
	w.Header().Set("Content-Type", "application/json")
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// Handle dispatches a single MCP JSON-RPC request.
func (s *Server) Handle(ctx context.Context, req rpcRequest) *rpcResponse {
	if req.JSONRPC != "2.0" || req.Method == "" {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32600, Message: "invalid JSON-RPC request"}}
	}
	if req.ID == nil {
		return nil // Notifications never get replies or invoke tools.
	}
	switch req.Method {
	case "initialize":
		var init struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) != 0 && json.Unmarshal(req.Params, &init) != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid initialize params"}}
		}
		if !supportedVersion(init.ProtocolVersion) {
			init.ProtocolVersion = protocolVersion
		}
		instructions := "Read-only. Start with tessera_service_map section=services or tessera_inspect_service section=summary. Use exact IDs and operation keys. Preview one operation with tessera_preview_operation. Check the full diff, active baselines and coverage gaps before judging compatibility."
		if s.local != nil && s.local.SourceOnly() {
			instructions = "Read-only local sources. Start with tessera_preflight (pass file and optional line or locations for impact, or omit both for an overview), or drill down with tessera_context and tessera_impact. Use tessera_plan before changing an operation. In a workspace, directories use basename/path and standalone files use stem/filename. No Git comparison or live traffic."
		} else if s.local != nil {
			instructions = "Read-only local project. Start with tessera_preflight (pass file and optional line or locations for impact plus matching diff findings, or omit both for tracked changes and recent history). Drill down with tessera_context, tessera_impact, tessera_review, tessera_history or tessera_watch. Use tessera_plan for intended changes and tessera_repair for tracked edits. Static evidence cannot establish live traffic."
		}
		if s.local != nil && s.local.HasServer() {
			instructions += " Cross-repo consumer dependencies are enriched read-only from the configured Tessera server and labeled by provenance."
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": init.ProtocolVersion,
				"instructions":    instructions,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "tessera", "version": config.Version},
			},
		}
	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: struct{}{}}
	case "tools/list":
		list := slices.Clone(s.availableTools())
		for i := range list {
			list[i].Annotations = map[string]bool{"readOnlyHint": true, "openWorldHint": false}
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": list},
		}
	case "tools/call":
		return s.handleToolCall(ctx, req)
	default:
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: fmt.Sprintf("method %q not found", req.Method)}}
	}
}

func (s *Server) handleToolCall(ctx context.Context, req rpcRequest) *rpcResponse {
	// Reject misplaced filters instead of silently running a query without
	// a service. MCP request metadata is private to the protocol layer.
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      json.RawMessage `json:"_meta"`
	}
	var args map[string]any
	decoder := json.NewDecoder(bytes.NewReader(req.Params))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&params) != nil || params.Name == "" ||
		(len(params.Arguments) > 0 && (json.Unmarshal(params.Arguments, &args) != nil || args == nil)) {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "Expected a tool name and optional arguments object. Put filters inside arguments."}}
	}
	out, err := s.callTool(ctx, params.Name, args)
	if rpc, ok := err.(*rpcError); ok {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: rpc}
	}
	if err != nil {
		var app *domain.AppError
		message := "Could not read Tessera data. Verify the database connection and retry."
		if errors.As(err, &app) {
			message = app.Code + ": " + app.Message
		} else if s.local != nil {
			message = err.Error()
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"isError": true,
				"content": []map[string]any{{"type": "text", "text": message}},
			},
		}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32603, Message: "cannot encode tool result"}}
	}
	result := map[string]any{"content": []map[string]any{{"type": "text", "text": string(data)}}}
	if len(data) > 0 && data[0] == '{' {
		result["structuredContent"] = json.RawMessage(data)
	}
	return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result}
}

func (s *Server) callTool(ctx context.Context, name string, args map[string]any) (any, error) {
	if err := validateArguments(s.availableTools(), name, args); err != nil {
		return nil, err
	}
	if s.local != nil {
		return s.callLocal(ctx, name, args)
	}
	str := func(key string) string {
		v, _ := args[key].(string)
		return strings.TrimSpace(v)
	}
	integer := func(key string, fallback int) int {
		if n, ok := args[key].(float64); ok {
			return int(n)
		}
		return fallback
	}
	if name == "tessera_service_map" {
		q := mapRequest{Section: str("section"), Service: str("service"), Environment: str("environment"), Team: str("team_id"), Kind: str("kind"),
			Full: args["include_operations"] == true, Expected: str("expected_map"), Limit: integer("limit", 6), Offset: integer("offset", 0)}
		if q.Section == "" && (args["limit"] != nil || args["offset"] != nil || args["expected_map"] != nil) {
			return nil, domain.InvalidInput("specify section=services or edges to page the map")
		}
		if q.Full && q.Section != "" {
			return nil, domain.InvalidInput("include_operations requires the combined map")
		}
		if q.Offset > 0 && q.Expected == "" {
			return nil, domain.InvalidInput("replay next_arguments with expected_map to continue")
		}
		var result any
		err := s.store.WithSnapshot(ctx, func(st store.Store) error {
			var err error
			result, err = buildServiceMap(ctx, st, q)
			return err
		})
		return result, err
	}
	compact := args["compact"] != false
	if name == "tessera_get_changeset" {
		if consumer := str("consumer_id"); consumer != "" {
			if !compact || (args["action_only"] == true && args["offset"] != nil) {
				return nil, domain.InvalidInput("consumer_id excludes contract text. Omit compact=false and do not combine action_only with offset")
			}
			if integer("offset", 0) > 0 && str("expected_review") == "" {
				return nil, domain.InvalidInput("replay next_arguments with expected_review to continue")
			}
			review, err := s.coordinator.GetConsumerReview(ctx, str("changeset_id"), consumer, false)
			if err != nil {
				return nil, err
			}
			return consumerPage(review, args["action_only"] == true, str("expected_review"), integer("limit", 3), integer("offset", 0))
		}
		if args["limit"] != nil || args["offset"] != nil || args["expected_review"] != nil {
			return nil, domain.InvalidInput("limit, offset and expected_review require consumer_id")
		}
		review, err := s.coordinator.GetReview(ctx, str("changeset_id"))
		if err == nil && args["action_only"] == true {
			return map[string]any{"changeset_id": review.ChangeSet.ID, "status": review.ChangeSet.Status,
				"producer": review.ChangeSet.ServiceName, "next_action": review.NextAction}, nil
		}
		if err == nil && compact {
			clearSpecs(review.ChangeSet.Changes)
		}
		return review, err
	}
	if name == "tessera_pending_changesets" && str("consumer_id") != "" {
		if !compact || args["offset"] != nil || args["service"] != nil || args["environment"] != nil || args["include_consumer"] == true {
			return nil, domain.InvalidInput("consumer_id selects only recorded assignments. Use limit and after_id for paging and omit producer filters")
		}
		limit := integer("limit", 5)
		page, err := s.coordinator.ConsumerInbox(ctx, str("consumer_id"), str("after_id"), limit)
		if err != nil {
			return nil, err
		}
		return inboxSummary(page, limit), nil
	}
	var serviceID string
	if ref := str("service"); ref != "" {
		svc, err := resolveService(ctx, s.store, ref, str("environment"))
		if err != nil {
			return nil, err
		}
		serviceID = svc.ID
	} else if str("environment") != "" || args["include_consumer"] == true {
		return nil, domain.InvalidInput("Specify service with environment or include_consumer")
	}
	switch name {
	case "tessera_release":
		return s.release(ctx, args, integer("limit", 5), integer("offset", 0))
	case "tessera_preview_operation":
		return s.previewOperation(ctx, previewRequest{
			Service: serviceID, Interface: str("interface_id"), Operation: str("operation"), Field: str("response_field"),
			Contract: str("expected_contract_id"), Expected: str("expected_preview"), Section: str("section"),
			Limit: integer("limit", 8), Offset: integer("offset", 0),
		})
	case "tessera_inspect_service":
		if section := str("section"); section != "" {
			if args["max_operations"] != nil {
				return nil, domain.InvalidInput("use limit and offset to page a section instead of max_operations")
			}
			req := inspectionRequest{
				Service: serviceID, Section: section, Expected: str("expected_inspection"),
				Dependency: str("dependency_id"), Consumer: str("consumer_id"), Interface: str("interface_id"), Filter: str("operation_filter"), Limit: integer("limit", 8), Offset: integer("offset", 0),
			}
			if section == "terms" {
				return s.inspectTerms(ctx, req)
			}
			return inspectSection(ctx, s.store, req)
		}
		if args["expected_inspection"] != nil || args["consumer_id"] != nil || args["interface_id"] != nil || args["dependency_id"] != nil {
			return nil, domain.InvalidInput("specify an inspection section with expected_inspection, consumer_id, interface_id or dependency_id")
		}
		return inspectService(ctx, s.store, serviceID, integer("limit", 20), integer("offset", 0), str("operation_filter"), integer("max_operations", 25))
	case "tessera_blast_radius":
		return blastRadius(ctx, s.store, serviceID, str("operation"), integer("max_depth", 5), integer("max_items", 10))
	case "tessera_check_contract":
		var age time.Duration
		if raw, ok := args["max_breaking_trace_age"].(string); ok {
			d, err := coordinator.ParseTraceAge(raw)
			if err != nil {
				return nil, err
			}
			age = d
		}
		if args["summary_only"] == true && !compact {
			return nil, domain.InvalidInput("summary_only excludes raw specs. Omit compact=false")
		}
		raw, _ := args["raw_spec"].(string)
		sub := coordinator.InterfaceSubmission{
			InterfaceName:      str("interface_name"),
			Protocol:           domain.Protocol(str("protocol")),
			RawSpec:            raw,
			PreserveGuarantees: true,
		}
		if id, ok := args["expected_contract_id"].(string); ok {
			sub.ExpectedContractID = &id
		}
		_, reviewBuild := args["review_commit"]
		result, err := s.coordinator.Check(ctx, coordinator.PublishInput{
			ReviewBuild: reviewBuild, CommitSHA: str("review_commit"),
			IncludeEvidence: args["include_evidence"] == true, ServiceID: serviceID, Interfaces: []coordinator.InterfaceSubmission{sub},
		})
		if err != nil {
			return nil, err
		}
		if e := result.Evidence; e != nil && len(e.Rows) > 10 {
			e.OmittedRows = len(e.Rows) - 10
			e.Rows = e.Rows[:10]
		}
		if args["require_baseline"] == true && len(result.MissingBaselines) > 0 {
			result.SafeToShip = false
			result.Summary = "Active baseline required. Verify the service, environment and interface with tessera_inspect_service before comparing this edit."
		}
		if args["require_breaking_traces"] == true || age > 0 {
			result.RequireBreakingTraces(age)
		}
		if args["require_breaking_callers"] == true {
			result.RequireBreakingCallers()
		}
		if args["summary_only"] == true {
			return result.Brief(), nil
		}
		if compact {
			clearSpecs(result.Changes)
		}
		return result, nil
	case "tessera_drift_report":
		return s.drift.Analyze(ctx, serviceID)
	case "tessera_pending_changesets":
		if args["summary_only"] == true {
			if args["offset"] != nil || !compact {
				return nil, domain.InvalidInput("summary_only uses after_id and excludes raw specs. Omit offset and compact=false")
			}
			return s.pendingSummaries(ctx, store.PendingFilter{ServiceID: serviceID, IncludeConsumer: args["include_consumer"] == true, AfterID: str("after_id"), Limit: integer("limit", 8)})
		}
		if args["after_id"] != nil {
			return nil, domain.InvalidInput("after_id requires summary_only")
		}
		filter := store.ChangeSetFilter{ServiceID: serviceID, Status: domain.ChangeSetPending, Limit: integer("limit", 100), Offset: integer("offset", 0)}
		if args["include_consumer"] == true {
			filter.ServiceID, filter.ParticipantID = "", serviceID
		}
		sets, err := s.store.ListChangeSets(ctx, filter)
		if err == nil && compact {
			for i := range sets {
				clearSpecs(sets[i].Changes)
			}
		}
		return sets, err
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

type pendingPage struct {
	Items []store.PendingSummary `json:"items"`
	Next  map[string]any         `json:"next_arguments,omitempty"`
}

func (s *Server) pendingSummaries(ctx context.Context, f store.PendingFilter) (*pendingPage, error) {
	limit := f.Limit
	f.Limit++
	items, err := s.store.ListPendingSummaries(ctx, f)
	if err != nil {
		return nil, err
	}
	result := &pendingPage{Items: items}
	if len(items) > limit {
		result.Items = items[:limit]
		next := map[string]any{"summary_only": true, "limit": limit, "after_id": items[limit-1].ID}
		if f.ServiceID != "" {
			next["service"] = f.ServiceID
			next["include_consumer"] = f.IncludeConsumer
		}
		result.Next = next
	}
	return result, nil
}

func clearSpecs(changes []domain.InterfaceChange) {
	for i := range changes {
		changes[i].RawSpec = ""
	}
}
