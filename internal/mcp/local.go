package mcp

import (
	"context"
	"fmt"
	"io"
)

// LocalProject is bound at process startup. No MCP request can select a
// filesystem path, run a command, or substitute a Git ref for a listed pair.
type LocalProject interface {
	Context(ctx context.Context, query string, limit, offset int) (any, error)
	Review(ctx context.Context, commit, findingID string, limit, offset int, freeze bool) (any, error)
	History(ctx context.Context, limit, offset int) (any, error)
}

// ServeLocal exposes only repository tools over the initiating process's
// pipes. The database-backed HTTP server never receives a LocalProject.
func ServeLocal(ctx context.Context, r io.Reader, w io.Writer, project LocalProject) error {
	if project == nil {
		return fmt.Errorf("missing local project")
	}
	return (&Server{local: project}).ServeStdio(ctx, r, w)
}

func (s *Server) availableTools() []toolSpec {
	if s.local == nil {
		return tools
	}
	return localTools
}

func localSchema(properties map[string]any) map[string]any {
	properties["offset"] = offsetArg
	properties["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "Maximum items to show, default 5. Counts cover the full result."}
	return map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
}

var localTools = []toolSpec{
	{Name: "tessera_context", Description: "Before editing, locate likely consumers, providers, registered handlers and API files in the selected checkout. Search by service, file or operation. Static evidence only.", InputSchema: localSchema(map[string]any{
		"query": map[string]any{"type": "string", "description": "Case-insensitive substring, e.g. GET /books or services/catalog. Omit for a project overview."},
	})},
	{Name: "tessera_review", Description: "After editing, review tracked contract, Go JSON and HTTP route changes. Read the decision, evidence and coverage before advising a human. No untracked files or live traffic. Omit commit for the configured comparison.", InputSchema: localSchema(map[string]any{
		"freeze":     map[string]any{"type": "boolean", "description": "Use the compatibility freeze gate. Missing HTTP registrations, Go JSON advisories and incomplete comparisons also fail. Pins the working tree baseline on first use for this session. Listed commit pairs remain independent."},
		"finding_id": textArg("From a finding with other_evidence. Returns that finding only, with limit and offset applied to its evidence. Repeat the original commit selection."),
		"commit":     map[string]any{"type": "string", "description": "Optional full head_commit returned by tessera_history in this session. Compares that commit to its first parent."},
	})},
	{Name: "tessera_history", Description: "Find recent contract edits and risks on a clean checkout. Reads up to 100 local first-parent comparisons. Use a returned head_commit with tessera_review to inspect a change.", InputSchema: localSchema(map[string]any{})},
}

func (s *Server) callLocal(ctx context.Context, name string, args map[string]any) (any, error) {
	limit := 5
	if n, ok := args["limit"].(float64); ok {
		limit = int(n)
	}
	offset, _ := args["offset"].(float64)
	switch name {
	case "tessera_context":
		query, _ := args["query"].(string)
		return s.local.Context(ctx, query, limit, int(offset))
	case "tessera_review":
		commit, _ := args["commit"].(string)
		id, _ := args["finding_id"].(string)
		freeze, _ := args["freeze"].(bool)
		return s.local.Review(ctx, commit, id, limit, int(offset), freeze)
	case "tessera_history":
		return s.local.History(ctx, limit, int(offset))
	}
	return nil, fmt.Errorf("unknown local tool %q", name)
}
