package mcp

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/usage"
)

func TestUsageResultClassification(t *testing.T) {
	s := &Server{}
	for _, tt := range []struct {
		tool, content, want string
		failed              bool
	}{
		{"tessera_context", `{"total_matches":0}`, "no_matches", false},
		{"tessera_context", `{"total_matches":7}`, "matches", false},
		{"tessera_context", `{"paired_groups":4}`, "returned", false},
		{"tessera_watch", `{"target":{"status":"changed"},"control":{"status":"unchanged"}}`, "changed", false},
		{"tessera_review", `{"status":"breaking","gate":"fail"}`, "breaking", false},
		{"tessera_impact", `{"status":"unresolved"}`, "unresolved", false},
		{"tessera_release", "check failed", "tool_error", true},
	} {
		result := map[string]any{"content": []map[string]any{{"text": tt.content}}, "isError": tt.failed}
		if !tt.failed {
			result["structuredContent"] = json.RawMessage(tt.content)
		}
		req := rpcRequest{Params: json.RawMessage(`{"name":"` + tt.tool + `","arguments":{"offset":2}}`)}
		var c usage.Call
		s.measure("other", req, &rpcResponse{Result: result}, time.Millisecond*2, func(call usage.Call) string { c = call; return "" })
		if c.Tool != tt.tool || c.Outcome != tt.want || c.TextBytes != int64(len(tt.content)) || !c.Page || c.Scope != "database" || c.Milliseconds != 2 || result["_meta"] != nil {
			t.Fatalf("%+v", c)
		}
	}
	if clientLabel(json.RawMessage(`{"clientInfo":{"name":"codex-hostname"}}`)) != "other" {
		t.Fatal("unrecognized client")
	}
}
