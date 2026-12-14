package mcp

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

func schema(properties map[string]any, required ...string) map[string]any {
	obj := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		obj["required"] = required
	}
	return obj
}

func textArg(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}
func flagArg(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc, "default": false}
}

var (
	serviceArg = textArg("Exact service ID, name or OTel service name. If ambiguous, supply the environment or use the ID from tessera_service_map.")
	envArg     = textArg("Environment of the named service, e.g. production. Requires service.")
	limitArg   = map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "Maximum results on this page."}
	offsetArg  = map[string]any{"type": "integer", "minimum": 0, "maximum": 2147483647, "description": "Number of results to skip. Defaults to zero."}
	compactArg = flagArg("Set true to leave raw_spec empty and save context space. Diffs and migration evidence remain.")
)

var tools = []toolSpec{
	{
		Name:        "tessera_service_map",
		Description: "Find service IDs, environments, owners and dependencies in the connected database. Edges point from consumer to producer. An empty map can mean no services have been imported.",
		InputSchema: schema(map[string]any{
			"team_id":     textArg("Filter to one team and its immediate neighbors."),
			"environment": textArg("Filter to one environment, e.g. production."),
		}),
	},
	{
		Name:        "tessera_inspect_service",
		Description: "Start here for a known service. Get its owner, exact interface names, active contract IDs, versions, operation keys, direct caller evidence and unknowns. The page covers dependency records, not unique services.",
		InputSchema: schema(map[string]any{
			"service": serviceArg, "environment": envArg, "limit": limitArg, "offset": offsetArg,
		}, "service"),
	},
	{
		Name:        "tessera_blast_radius",
		Description: "Find downstream consumers and owning teams. An operation filter applies only to direct calls and includes wildcard dependencies. Later hops show possible propagation. Inspect unknowns before concluding there is no impact.",
		InputSchema: schema(map[string]any{
			"service": serviceArg, "environment": envArg,
			"operation": textArg("Exact key from tessera_inspect_service, e.g. GET /orders/{id}, orders.v1.Orders/Get or Query.order. Omit for the whole service."),
			"max_depth": map[string]any{"type": "integer", "minimum": 1, "maximum": 2147483647, "default": 5, "description": "Traversal depth. Set to 1 for direct consumers only."},
		}, "service"),
	},
	{
		Name:        "tessera_check_contract",
		Description: "Dry-run one complete candidate against the active contract, retaining operational guarantees. Use require_baseline for edits. Read missing_baselines, coverage_gaps, per-interface diffs and affected_services with owner and migration steps. safe_to_ship reflects policy, not proof of compatibility.",
		InputSchema: schema(map[string]any{
			"service": serviceArg, "environment": envArg,
			"interface_name":       textArg("Exact name from tessera_inspect_service. A new name starts without a baseline."),
			"protocol":             map[string]any{"type": "string", "enum": []string{"openapi", "grpc", "graphql"}},
			"raw_spec":             textArg("Full OpenAPI YAML/JSON, self-contained .proto or Tessera protobuf bundle, or GraphQL SDL. No file paths."),
			"expected_contract_id": textArg("Active contract ID from tessera_inspect_service. A mismatch returns CHECK_STALE. Empty string expects no active contract."),
			"require_baseline":     flagArg("If no active version exists, return safe_to_ship=false instead of treating this as an initial publication."),
			"compact":              compactArg,
		}, "service", "interface_name", "protocol", "raw_spec"),
	},
	{
		Name:        "tessera_drift_report",
		Description: "Compare published operations and dependencies with observed OTLP traffic. Check for shadow endpoints, zombie operations, undeclared consumers, stale dependencies and SLO breaches. Omit service for all services.",
		InputSchema: schema(map[string]any{"service": serviceArg, "environment": envArg}),
	},
	{
		Name:        "tessera_get_changeset",
		Description: "Start with action_only to identify the next verification or owner decision. Re-read the full review for responses, conflicts, coverage gaps and migration steps before acting.",
		InputSchema: schema(map[string]any{"changeset_id": textArg("ID from tessera_pending_changesets."), "compact": compactArg, "action_only": flagArg("Return the current next_action and proposal identity only. A decision is not permission to act.")}, "changeset_id"),
	},
	{
		Name:        "tessera_pending_changesets",
		Description: "Find pending proposals by producer, optionally including proposals affecting it as a consumer. Omit service for all. Default 100 entries. When a page is full, advance offset to check for more.",
		InputSchema: schema(map[string]any{"service": serviceArg, "environment": envArg, "limit": limitArg, "offset": offsetArg, "include_consumer": flagArg("Include proposals where the specified service is an affected consumer."), "compact": compactArg}),
	},
}

// Check the small subset of JSON Schema used by the tools before dispatch.
// An invalid or misspelled filter must never turn into a fleet-wide query.
func validateArguments(specs []toolSpec, name string, args map[string]any) error {
	i := slices.IndexFunc(specs, func(s toolSpec) bool { return s.Name == name })
	if i < 0 {
		return &rpcError{Code: -32602, Message: fmt.Sprintf("Unknown tool %q. Use tools/list to find available tools.", name)}
	}
	schema := specs[i].InputSchema
	properties, _ := schema["properties"].(map[string]any)
	required, _ := schema["required"].([]string)
	for _, k := range required {
		if _, ok := args[k]; !ok {
			return domain.InvalidInput(k + " is required")
		}
	}
	for _, k := range slices.Sorted(maps.Keys(args)) {
		prop, ok := properties[k].(map[string]any)
		if !ok {
			return domain.InvalidInput(fmt.Sprintf("Unknown argument %q for %s. Check tools/list for accepted arguments.", k, name))
		}
		switch prop["type"] {
		case "string":
			v, ok := args[k].(string)
			if !ok {
				return domain.InvalidInput(k + " must be a string")
			}
			if strings.TrimSpace(v) == "" && !(k == "expected_contract_id" && v == "") {
				return domain.InvalidInput(k + " cannot be blank")
			}
			if enum, ok := prop["enum"].([]string); ok && !slices.Contains(enum, v) {
				return domain.InvalidInput(k + " must be one of " + strings.Join(enum, ", "))
			}
		case "boolean":
			if _, ok := args[k].(bool); !ok {
				return domain.InvalidInput(k + " must be a boolean")
			}
		case "integer":
			n, ok := args[k].(float64)
			if !ok || n != math.Trunc(n) {
				return domain.InvalidInput(k + " must be an integer")
			}
			if min, ok := prop["minimum"].(int); ok && n < float64(min) {
				return domain.InvalidInput(fmt.Sprintf("%s must be at least %d", k, min))
			}
			if max, ok := prop["maximum"].(int); ok && n > float64(max) {
				return domain.InvalidInput(fmt.Sprintf("%s cannot exceed %d", k, max))
			}
		default:
			return domain.InvalidInput("Unsupported argument " + k)
		}
	}
	return nil
}
