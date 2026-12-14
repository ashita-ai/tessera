package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/topology"
)

// Server exposes Tessera's service map, blast-radius, contract checking, and drift
// analysis via the Model Context Protocol (JSON-RPC 2.0 over stdio or HTTP).
type Server struct {
	store       store.Store
	coordinator *coordinator.Coordinator
	graph       *topology.GraphBuilder
	drift       *topology.DriftAnalyzer
}

// NewServer constructs an MCP server wired to Tessera's core services.
func NewServer(st store.Store, coord *coordinator.Coordinator, zombieWindow time.Duration) *Server {
	return &Server{
		store:       st,
		coordinator: coord,
		graph:       topology.NewGraphBuilder(st),
		drift:       topology.NewDriftAnalyzer(st, zombieWindow),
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
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

var tools = []toolSpec{
	{
		Name:        "tessera_service_map",
		Description: "Return the live service topology graph (services, protocols, teams, and dependency edges with OTLP call counts and latency).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"team_id":     map[string]any{"type": "string", "description": "Optional team ID filter"},
				"environment": map[string]any{"type": "string", "description": "Optional environment filter (e.g. production)"},
			},
		},
	},
	{
		Name:        "tessera_blast_radius",
		Description: "Calculate direct and transitive downstream services impacted by changing a service or specific operation (e.g. 'GET /orders/{id}' or 'orders.v1.OrderService/GetOrder').",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"service"},
			"properties": map[string]any{
				"service":   map[string]any{"type": "string", "description": "Service ID or name"},
				"operation": map[string]any{"type": "string", "description": "Optional exact operation key"},
				"max_depth": map[string]any{"type": "integer", "description": "Max traversal depth (default 5)"},
			},
		},
	},
	{
		Name:        "tessera_check_contract",
		Description: "Dry-run a proposed OpenAPI, gRPC (.proto), or GraphQL spec against a service's active contract and live consumer topology to check breaking changes and blast radius.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"service", "interface_name", "protocol", "raw_spec"},
			"properties": map[string]any{
				"service":        map[string]any{"type": "string", "description": "Service ID or name"},
				"interface_name": map[string]any{"type": "string", "description": "Interface name (e.g. http, grpc)"},
				"protocol":       map[string]any{"type": "string", "enum": []string{"openapi", "grpc", "graphql"}},
				"raw_spec":       map[string]any{"type": "string", "description": "Full OpenAPI YAML/JSON, .proto, or GraphQL SDL spec"},
			},
		},
	},
	{
		Name:        "tessera_drift_report",
		Description: "Reconcile published service contracts against live OTLP traffic to surface shadow endpoints, zombie operations, undeclared consumers, stale dependencies, and SLO breaches.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service": map[string]any{"type": "string", "description": "Optional service ID or name"},
			},
		},
	},
	{
		Name:        "tessera_get_changeset",
		Description: "Inspect a proposal, consumer migration steps, responses, and any changes since review. This tool only reads the review.",
		InputSchema: map[string]any{
			"type":       "object",
			"required":   []string{"changeset_id"},
			"properties": map[string]any{"changeset_id": map[string]any{"type": "string", "description": "ID from tessera_pending_changesets"}},
		},
	},
	{
		Name:        "tessera_pending_changesets",
		Description: "List pending atomic breaking-change proposals awaiting downstream service acknowledgments.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service": map[string]any{"type": "string", "description": "Optional service ID or name"},
			},
		},
	},
}

// ServeStdio runs the MCP JSON-RPC server over stdin/stdout (newline-delimited JSON).
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	enc := json.NewEncoder(w)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			if err := enc.Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}}); err != nil {
				return err
			}
			continue
		}
		resp := s.Handle(ctx, req)
		if resp != nil {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

// ServeHTTP exposes MCP over HTTP JSON-RPC (POST /mcp).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req rpcRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024*1024)).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "invalid json"}})
		return
	}
	resp := s.Handle(r.Context(), req)
	w.Header().Set("Content-Type", "application/json")
	if resp == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// Handle dispatches a single MCP JSON-RPC request.
func (s *Server) Handle(ctx context.Context, req rpcRequest) *rpcResponse {
	switch req.Method {
	case "initialize":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "tessera", "version": config.Version},
			},
		}
	case "notifications/initialized":
		return nil
	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": tools},
		}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}
		}
		out, err := s.callTool(ctx, params.Name, params.Arguments)
		if err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
				},
			}
		}
		pretty, _ := json.MarshalIndent(out, "", "  ")
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(pretty)}},
			},
		}
	default:
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: fmt.Sprintf("method %q not found", req.Method)}}
	}
}

func (s *Server) callTool(ctx context.Context, name string, args map[string]any) (any, error) {
	str := func(k string) string {
		v, _ := args[k].(string)
		return strings.TrimSpace(v)
	}
	resolveServiceID := func(ref string) (string, error) {
		if ref == "" {
			return "", nil
		}
		if svc, err := s.store.GetService(ctx, ref); err == nil {
			return svc.ID, nil
		}
		if svc, err := s.store.GetServiceByName(ctx, ref, "production"); err == nil {
			return svc.ID, nil
		}
		if svc, err := s.store.GetServiceByOTelName(ctx, ref); err == nil {
			return svc.ID, nil
		}
		return "", domain.NotFound("service", ref)
	}

	switch name {
	case "tessera_service_map":
		return s.graph.BuildServiceGraph(ctx, str("team_id"), str("environment"))
	case "tessera_blast_radius":
		svcID, err := resolveServiceID(str("service"))
		if err != nil {
			return nil, err
		}
		depth := 5
		if d, ok := args["max_depth"].(float64); ok && int(d) > 0 {
			depth = int(d)
		}
		return s.graph.BlastRadius(ctx, svcID, str("operation"), depth)
	case "tessera_check_contract":
		svcID, err := resolveServiceID(str("service"))
		if err != nil {
			return nil, err
		}
		return s.coordinator.Check(ctx, coordinator.PublishInput{
			ServiceID: svcID,
			Interfaces: []coordinator.InterfaceSubmission{{
				InterfaceName:      str("interface_name"),
				Protocol:           domain.Protocol(str("protocol")),
				RawSpec:            str("raw_spec"),
				PreserveGuarantees: true,
			}},
		})
	case "tessera_drift_report":
		svcID, err := resolveServiceID(str("service"))
		if err != nil {
			return nil, err
		}
		return s.drift.Analyze(ctx, svcID)
	case "tessera_get_changeset":
		id := str("changeset_id")
		if id == "" {
			return nil, domain.InvalidInput("changeset_id is required")
		}
		return s.coordinator.GetReview(ctx, id)
	case "tessera_pending_changesets":
		svcID, err := resolveServiceID(str("service"))
		if err != nil {
			return nil, err
		}
		return s.store.ListChangeSets(ctx, store.ChangeSetFilter{
			ServiceID: svcID,
			Status:    domain.ChangeSetPending,
		})
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}
