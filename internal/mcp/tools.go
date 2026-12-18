package mcp

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/coordinator"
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
	compactArg = map[string]any{"type": "boolean", "default": true, "description": "Leave raw_spec empty. Set false to include full contract text. Diffs and migration evidence remain."}
)

var tools = []toolSpec{
	{
		Name:        "tessera_service_map",
		Description: "Start with section=services for IDs ranked by callers with named operations. Follow section=edges for consumer to producer links. Counts reflect the selected graph. Omit section for the combined map.",
		InputSchema: schema(map[string]any{
			"section": map[string]any{"type": "string", "enum": []string{"services", "edges"}, "description": "Six entries per page by default. Replay next_arguments."},
			"limit":   limitArg, "offset": offsetArg,
			"expected_map":       textArg("Pin the filtered graph to map_id. Traffic samples can change."),
			"team_id":            textArg("Filter to one team and its immediate neighbors."),
			"environment":        textArg("Filter to one environment, e.g. production."),
			"service":            textArg("Filter to one service (ID, name or OTel name) and its immediate neighbors."),
			"kind":               map[string]any{"type": "string", "enum": []string{"service", "database", "queue", "external"}, "description": "Filter nodes to one kind (service, database, queue, or external)."},
			"include_operations": flagArg("Set true to return full per-operation edge stats instead of compact edge summaries."),
		}),
	},
	{
		Name:        "tessera_preview_operation",
		Description: "Before editing, compare required reviews for a breaking vs compatible change scoped to one exact active operation. Optionally model removal of a documented OpenAPI response_field. Hypothetical only. Use tessera_check_contract for the full diff.",
		InputSchema: schema(map[string]any{
			"service":              serviceArg,
			"environment":          envArg,
			"interface_id":         textArg("Required for shared operation keys."),
			"operation":            textArg("Exact active key from tessera_inspect_service section=operations."),
			"response_field":       textArg("Exact non-wildcard path from section=response_fields."),
			"expected_contract_id": textArg("Pin the active revision."),
			"expected_preview":     textArg("Pin evidence to a previous preview_id. Replay next_arguments for more."),
			"section":              map[string]any{"type": "string", "enum": []string{"consumers", "evidence", "conditions", "response_fields"}, "default": "consumers"},
			"limit":                limitArg,
			"offset":               offsetArg,
		}, "service", "operation"),
	},
	{
		Name:        "tessera_inspect_service",
		Description: "For a known service start with section=summary for consumers, evidence sources and release condition counts. Follow one section with expected_inspection. Omit section for the combined view (20 dependencies and 25 keys per interface).",
		InputSchema: schema(map[string]any{
			"service":             serviceArg,
			"section":             map[string]any{"type": "string", "enum": []string{"summary", "interfaces", "operations", "dependencies", "conditions", "fields", "agreements", "terms"}, "description": "Summary pages consumers. Agreements ranks specific links by gaps and callers. Terms checks one standing declaration across releases. Conditions include interface-wide obligations. Replay next_arguments for more."},
			"expected_inspection": textArg("Pin the inspection_id. For section=terms only, use the independently saved agreement SHA-256. Requires section."),
			"dependency_id":       textArg("Exact declaration ID for section=terms or section=fields."),
			"consumer_id":         textArg("Exact consumer ID for dependencies, conditions or agreements."),
			"interface_id":        textArg("Exact interface ID for operations, conditions or agreements."),
			"environment":         envArg,
			"limit":               limitArg,
			"offset":              offsetArg,
			"operation_filter":    textArg("Case-insensitive substring for operations, dependencies, agreements or the combined view. Dependencies retain wildcards."),
			"max_operations":      map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "default": 25, "description": "Maximum operation_keys returned per interface (defaults to 25)."},
		}, "service"),
	},
	{
		Name:        "tessera_blast_radius",
		Description: "Find downstream consumers and owning teams. An operation filter applies only to direct calls and includes wildcard dependencies. Operations and call sites per hop are capped by max_items (default 10) with omitted counts. Inspect unknowns before concluding there is no impact.",
		InputSchema: schema(map[string]any{
			"service": serviceArg, "environment": envArg,
			"operation": textArg("Exact key from tessera_inspect_service, e.g. GET /orders/{id}, orders.v1.Orders/Get or Query.order. Omit for the whole service."),
			"max_depth": map[string]any{"type": "integer", "minimum": 1, "maximum": 2147483647, "default": 5, "description": "Traversal depth. Set to 1 for direct consumers only."},
			"max_items": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 10, "description": "Maximum operations and call_sites returned per impacted service hop (defaults to 10)."},
		}, "service"),
	},
	{
		Name:        "tessera_check_contract",
		Description: "Dry-run one complete candidate against the active contract, retaining operational guarantees. Use require_baseline for edits. Read missing_baselines, coverage_gaps, per-interface diffs and affected_services with owner and migration steps. safe_to_ship reflects policy, not proof of compatibility.",
		InputSchema: schema(map[string]any{
			"service": serviceArg, "environment": envArg,
			"interface_name":           textArg("Exact name from tessera_inspect_service. A new name starts without a baseline."),
			"protocol":                 map[string]any{"type": "string", "enum": []string{"openapi", "grpc", "graphql"}},
			"raw_spec":                 textArg("Full OpenAPI YAML/JSON, self-contained .proto or Tessera protobuf bundle, or GraphQL SDL. No file paths."),
			"review_commit":            textArg("Full lowercase producer Git SHA. Apply consumer conditions across this active interface even if the spec is unchanged. Verify the spec at this commit separately."),
			"expected_contract_id":     textArg("Active contract ID from tessera_inspect_service. A mismatch returns CHECK_STALE. Empty string expects no active contract."),
			"require_baseline":         flagArg("If no active version exists, return safe_to_ship=false instead of treating this as an initial publication."),
			"max_breaking_trace_age":   textArg("Require linked server timestamps within a positive duration such as 24h for each breaking operation."),
			"require_breaking_traces":  flagArg("Require a linked OTLP client and server span per breaking operation. Unknown scope also holds the check."),
			"require_breaking_callers": flagArg("Hold this check when a breaking operation lacks a specific active caller or a break has unknown scope."),
			"summary_only":             flagArg("Keep the token, input hashes, baseline IDs, totals and up to five findings, consumers and optional evidence rows."),
			"compact":                  compactArg,
			"include_evidence":         flagArg("Include the first ten decision evidence rows and an omitted count. Counts can overlap."),
		}, "service", "interface_name", "protocol", "raw_spec"),
	},
	{
		Name:        "tessera_drift_report",
		Description: "Compare published operations and dependencies with observed OTLP traffic. Check for shadow endpoints, zombie operations, undeclared consumers, stale dependencies and SLO breaches. Omit service for all services.",
		InputSchema: schema(map[string]any{"service": serviceArg, "environment": envArg}),
	},
	{
		Name:        "tessera_get_changeset",
		Description: "Start with action_only for the next task. Use consumer_id for one downstream service's current work, response ID and publication risk. Follow next_arguments for steps and conditions. Use more_fields[].inspect_arguments with tessera_inspect_service for longer declarations. Recheck before acting.",
		InputSchema: schema(map[string]any{
			"changeset_id": textArg("ID from tessera_pending_changesets."),
			"compact":      compactArg, "action_only": flagArg("Return the current decision without impact lists. This does not authorize action."),
			"consumer_id":     textArg("Exact consumer service ID. Returns only its work, including when another service is first."),
			"expected_review": textArg("Pin a consumer page to review_id."),
			"limit":           map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "Items per consumer list. Defaults to three."},
			"offset":          offsetArg,
		}, "changeset_id"),
	},
	{
		Name:        "tessera_release",
		Description: "Explain a recorded release by contract_id, changeset_id or receipt_id. For current holds on the entire publication use contract_id with section=current. On baseline mismatch, section=transition explains a direct rollout from your deployment pins without granting approval. For a separate direct review use section=rollout with the same pins. With deployed baselines use section=agreements for caller links and conditions or section=missing_callers for breaking changes lacking specific callers. Use section=missing_traces for missing client/server links. Use section=callers with deployed baselines to page through new links and increased unconfirmed spans since review. Use section=readers with consumer_id and deployed baselines to check consumer_commits or producer_artifacts against each signed report. Evidence rows overlap. Use next_arguments for more.",
		InputSchema: schema(map[string]any{
			"contract_id":            textArg("Exact contract ID from tessera_inspect_service."),
			"changeset_id":           textArg("Review ID. Defaults to the publication, never a pending proposal."),
			"receipt_id":             textArg("Immutable receipt ID from a review, publication or audit event."),
			"phase":                  map[string]any{"type": "string", "enum": []string{"proposed", "published"}, "description": "With changeset_id only."},
			"expected_sha256":        textArg("Fail if the recorded checksum differs."),
			"section":                map[string]any{"type": "string", "enum": []string{"evidence", "obligations", "interfaces", "coverage_gaps", "current", "transition", "rollout", "readers", "callers", "agreements", "missing_callers", "missing_traces"}, "default": "evidence"},
			"expected_status":        textArg("Live status digest from next_arguments. For readers, provide review_sha256 or none to require no rollout."),
			"initial_interfaces":     map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1}, "minItems": 1, "maxItems": 100, "uniqueItems": true, "description": "For current, transition, rollout, callers or readers, name each interface expected to have no prior contract. Include from_contract_ids for existing ones."},
			"from_contract_ids":      map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1}, "minItems": 1, "maxItems": 100, "uniqueItems": true, "description": "For current, transition, rollout, callers or readers, pin the actually deployed contract IDs for all reviewed interfaces. Obtain independently from deployment records."},
			"consumer_id":            textArg("Exact consumer ID for evidence, obligations or readers."),
			"consumer_commits":       map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 40}, "minItems": 1, "maxItems": 32, "uniqueItems": true, "description": "Full lowercase Git hashes from independent deployment inventory. For readers only."},
			"max_breaking_trace_age": textArg("For missing_traces, include links without a reported server end time within this age (e.g. 24h)."),
			"require_agreements":     map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 66}, "minItems": 1, "maxItems": coordinator.MaxAgreements, "uniqueItems": true, "description": "For current or rollout, fail on changed standing terms. Supply DECLARATION_ID=SHA256 pairs from an independently reviewed policy."},
			"producer_artifacts":     map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 73}, "minItems": 1, "maxItems": 16, "uniqueItems": true, "description": "Exact NAME=sha256:DIGEST set from the producer build. For readers only."},
			"operation":              textArg("Exact evidence operation key."),
			"interface_id":           textArg("Exact evidence interface ID."),
			"limit":                  map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "default": 5},
			"offset":                 offsetArg,
		}),
	},
	{
		Name:        "tessera_pending_changesets",
		Description: "Find pending proposals. Pass consumer_id for a downstream inbox and review_arguments. Otherwise use summary_only for eight headers or omit for up to 100 proposals.",
		InputSchema: schema(map[string]any{
			"consumer_id": textArg("Exact consumer ID instead of service. Lists recorded assignments, including answered reviews. Follow next_arguments."),
			"service":     serviceArg, "environment": envArg, "limit": limitArg, "offset": offsetArg,
			"include_consumer": flagArg("Include proposals where the service is an affected consumer."),
			"summary_only":     flagArg("List headers in creation order, newest first. Continue with after_id instead of offset."),
			"after_id":         textArg("Previous page's last changeset_id. Requires summary_only or consumer_id."),
			"compact":          compactArg,
		}),
	},
}

// Check the small subset of JSON Schema used by the tools before dispatch.
// An invalid or misspelled filter must never turn into a fleet-wide query.
func validateArguments(specs []toolSpec, name string, args map[string]any) error {
	i := slices.IndexFunc(specs, func(s toolSpec) bool { return s.Name == name })
	if i < 0 {
		return &rpcError{Code: -32602, Message: fmt.Sprintf("Unknown tool %q. Use tools/list to find available tools.", name)}
	}
	return validateObject(specs[i].InputSchema, name, args)
}

func validateObject(schema map[string]any, name string, args map[string]any) error {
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
		case "array":
			values, ok := args[k].([]any)
			minItems, maxItems := prop["minItems"].(int), prop["maxItems"].(int)
			if !ok || len(values) < minItems || len(values) > maxItems {
				return domain.InvalidInput(fmt.Sprintf("%s must be an array of %d to %d items", k, minItems, maxItems))
			}
			item := prop["items"].(map[string]any)
			for i, value := range values {
				if item["type"] == "string" {
					if v, ok := value.(string); !ok || strings.TrimSpace(v) == "" {
						return domain.InvalidInput(fmt.Sprintf("%s[%d] must be a nonempty string", k, i))
					}
					continue
				}
				obj, ok := value.(map[string]any)
				if !ok {
					return domain.InvalidInput(fmt.Sprintf("%s[%d] must be an object", k, i))
				}
				if err := validateObject(item, name, obj); err != nil {
					return domain.InvalidInput(fmt.Sprintf("%s[%d]: %v", k, i, err))
				}
			}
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
