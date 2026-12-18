package mcp

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/usage"
)

// Client labels are self-reported. Never persist the original name, version
// or client metadata.
func clientLabel(params json.RawMessage) string {
	var init struct{ ClientInfo struct{ Name string } }
	if json.Unmarshal(params, &init) == nil {
		switch strings.ToLower(init.ClientInfo.Name) {
		case "codex", "codex-mcp-client":
			return "codex"
		case "claude-code", "claude code":
			return "claude"
		case "cursor", "cursor-vscode":
			return "cursor"
		case "antigravity":
			return "antigravity"
		}
	}
	return "other"
}

// Only the stdio loop has access to the observer. HTTP clients and tools
// cannot start or stop collection or read the device's usage history.
func (s *Server) measure(client string, req rpcRequest, resp *rpcResponse, elapsed time.Duration, observe usage.Observer) {
	var params struct {
		Name      string
		Arguments struct{ Offset int }
	}
	_ = json.Unmarshal(req.Params, &params)
	c := usage.Call{Client: client, Scope: "database", Tool: params.Name, Page: params.Arguments.Offset > 0, Milliseconds: elapsed.Milliseconds(), Outcome: "returned"}
	if s.local != nil {
		c.Scope = "project"
		if s.local.SourceOnly() {
			c.Scope = "workspace"
		}
	}
	result, _ := resp.Result.(map[string]any)
	content, _ := result["content"].([]map[string]any)
	for _, block := range content {
		text, _ := block["text"].(string)
		c.TextBytes += int64(len(text))
	}
	switch {
	case resp.Error != nil:
		c.Outcome = "rpc_error"
	case result["isError"] == true:
		c.Outcome = "tool_error"
	default:
		data, _ := result["structuredContent"].(json.RawMessage)
		var fields struct {
			Status       string
			Gate         string
			TotalMatches *int `json:"total_matches"`
			Target       struct{ Status string }
		}
		if json.Unmarshal(data, &fields) == nil {
			c.Gate = fields.Gate
			switch {
			case fields.Status != "":
				c.Outcome = fields.Status
			case c.Tool == "tessera_watch":
				c.Outcome = fields.Target.Status
			case fields.TotalMatches != nil:
				c.Outcome = "matches"
				if *fields.TotalMatches == 0 {
					c.Outcome = "no_matches"
				}
			}
		}
	}
	if id := observe(c); id != "" && result != nil {
		result["_meta"] = map[string]string{"tessera/call_id": id}
	}
}
