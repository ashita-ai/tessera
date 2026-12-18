package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadOnlyToolsAndNegotiation(t *testing.T) {
	s := &Server{}
	const requests = `{"jsonrpc":"2.0","id":9007199254740993,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}
{"jsonrpc":"2.0","method":"tools/call","params":{"name":"tessera_service_map"}}
{"jsonrpc":"2.0","id":"ping-id","method":"ping"}
{"jsonrpc":"2.0","id":3,"method":"tools/list"}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"tessera_review"}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"tessera_drift_report","arguments":42}}
{"jsonrpc":"2.0","id":6,"method":"initialize","params":{"protocolVersion":"future-version"}}
{"jsonrpc":"2.0","id":7,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`
	var out bytes.Buffer
	if err := s.ServeStdio(t.Context(), strings.NewReader(requests), &out, nil); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 7 || !strings.Contains(lines[0], "9007199254740993") || !strings.Contains(lines[0], "2025-06-18") || !strings.Contains(lines[0], "tessera_inspect_service") || !strings.Contains(lines[1], `"result":{}`) || !strings.Contains(lines[5], protocolVersion) || !strings.Contains(lines[6], "2024-11-05") {
		t.Fatal(out.String())
	}
	var listing struct{ Result struct{ Tools []toolSpec } }
	if err := json.Unmarshal([]byte(lines[2]), &listing); err != nil || len(listing.Result.Tools) != len(tools) {
		t.Fatal(lines[2])
	}
	for _, tool := range listing.Result.Tools {
		if !tool.Annotations["readOnlyHint"] || tool.InputSchema["additionalProperties"] != false || tool.Name == "tessera_review" {
			t.Fatalf("incorrect database tools: %+v", tool)
		}
	}
	for _, line := range lines[3:5] {
		if !strings.Contains(line, `"code":-32602`) {
			t.Fatalf("expected invalid params: %s", line)
		}
	}
}

func TestValidationRejectsUnscopedAndMalformedQueries(t *testing.T) {
	// Deliberately omit a database. Invalid arguments must stop before any read.
	s := &Server{}
	for _, params := range []string{
		`{"name":"tessera_drift_report","arguments":null}`,
		`{"name":"tessera_drift_report","service":"checkout"}`,
	} {
		response := s.Handle(t.Context(), rpcRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: json.RawMessage(params)})
		if response.Error == nil || response.Error.Code != -32602 {
			t.Fatalf("expected invalid params for %s: %+v", params, response)
		}
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		key  string
	}{
		{"tessera_drift_report", map[string]any{"servce": "a"}, "servce"},
		{"tessera_pending_changesets", map[string]any{"environment": "dev"}, "service"},
		{"tessera_pending_changesets", map[string]any{"service": false}, "service"},
		{"tessera_pending_changesets", map[string]any{"include_consumer": true}, "service"},
		{"tessera_get_changeset", map[string]any{"changeset_id": "  "}, "changeset_id"},
		{"tessera_blast_radius", map[string]any{}, "service"},
		{"tessera_blast_radius", map[string]any{"service": "a", "max_depth": 2.5}, "integer"},
		{"tessera_blast_radius", map[string]any{"service": "a", "max_depth": 0}, "at least 1"},
		{"tessera_blast_radius", map[string]any{"service": "a", "operation": nil}, "operation"},
		{"tessera_inspect_service", map[string]any{"service": "a", "limit": 201}, "200"},
		{"tessera_pending_changesets", map[string]any{"compact": "true"}, "boolean"},
		{"tessera_check_contract", map[string]any{"service": "a", "protocol": "http", "raw_spec": "{}", "interface_name": "api"}, "openapi"},
	} {
		if msg := call(t, s, tc.name, tc.args, nil); !strings.Contains(msg, tc.key) {
			t.Errorf("wanted %q in %s", tc.key, msg)
		}
	}
}

func TestHTTPTransport(t *testing.T) {
	s := &Server{}
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for _, tc := range []struct {
		body, origin, allowed, version string
		status                         int
	}{
		{ping, "", "", "", 200},
		{ping, "http://example.com", "*", protocolVersion, 200},
		{ping, "https://tools.example.com", "https://tools.example.com", protocolVersion, 200},
		{ping, "https://other.example.com", "*", protocolVersion, 403},
		{ping, "", "", "unknown", 400},
		{ping + ping, "", "", "", 400},
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, "", "", "", 202},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://example.com/mcp", strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		req.Header.Set("MCP-Protocol-Version", tc.version)
		rec := httptest.NewRecorder()
		rec.Header().Set("Access-Control-Allow-Origin", tc.allowed)
		s.ServeHTTP(rec, req)
		if rec.Code != tc.status || tc.status == 202 && rec.Body.Len() != 0 {
			t.Errorf("request %+v, got %d %s", tc, rec.Code, rec.Body.String())
		}
	}
}
