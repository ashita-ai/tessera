package engine

import (
	"fmt"

	"github.com/ashita-ai/tessera/internal/domain"
)

// migrationSuggestion gives the producer a concrete compatibility option. Keep
// advice alongside the diff so CI, the API and the UI see the same guidance.
func migrationSuggestion(ch domain.DiffChange) string {
	switch ch.Code {
	case "REQUEST_PATTERN_ADDED":
		return "Keep accepting old strings while callers check their values against the new pattern."
	case "RESPONSE_PATTERN_REMOVED":
		return "Keep emitting strings that match the previous pattern until clients relax their validators."
	case "REQUEST_UNIQUE_ITEMS_ADDED":
		return "Accept repeated values until callers can guarantee unique array entries."
	case "RESPONSE_UNIQUE_ITEMS_REMOVED":
		return "Keep response entries unique until clients can process duplicates."
	case "REQUEST_ADDITIONAL_PROPERTIES_FORBIDDEN":
		return "Continue accepting extra keys while clients remove them from requests."
	case "RESPONSE_ADDITIONAL_PROPERTIES_ALLOWED", "RESPONSE_CLOSED_FIELD_ADDED":
		return "Delay emitting new keys until clients accept additional response properties."
	case "RESPONSE_FIELD_REMOVED", "RESPONSE_FIELD_MADE_OPTIONAL", "RESPONSE_MADE_NULLABLE":
		if ch.FieldPath != "" {
			return fmt.Sprintf("Keep returning %q with its previous guarantees until callers can handle its absence.", ch.FieldPath)
		}
	case "REQUEST_PARAM_ADDED_REQUIRED", "REQUEST_PARAM_MADE_REQUIRED", "REQUEST_FIELD_ADDED_REQUIRED", "REQUEST_FIELD_MADE_REQUIRED", "REQUEST_BODY_MADE_REQUIRED":
		return "Accept requests that omit this input while callers migrate. Enforce it once every caller sends it."
	case "REQUEST_PARAM_MADE_OPTIONAL", "REQUEST_FIELD_MADE_OPTIONAL", "REQUEST_BODY_MADE_OPTIONAL":
		return "Deploy support for omitted inputs on every server before clients stop sending them."
	case "RESPONSE_FIELD_MADE_REQUIRED":
		return "Return this field on every server before clients assume it is always present."
	case "REQUEST_ENUM_VALUE_REMOVED":
		return fmt.Sprintf("Continue accepting %q until callers stop sending it.", ch.OldValue)
	case "REQUEST_ENUM_VALUE_ADDED":
		return fmt.Sprintf("Deploy support for %q on every server before clients start sending it.", ch.NewValue)
	case "RESPONSE_ENUM_VALUE_REMOVED":
		return fmt.Sprintf("Keep accepting %q in client responses until all servers stop returning it.", ch.OldValue)
	case "REQUEST_MEDIA_TYPE_REMOVED":
		return fmt.Sprintf("Keep accepting %s until clients update their Content-Type header and payload encoder.", ch.OldValue)
	case "RESPONSE_MEDIA_TYPE_REMOVED":
		return fmt.Sprintf("Keep serving %s until clients update their Accept header and response decoder.", ch.OldValue)
	case "REQUEST_MEDIA_TYPE_ADDED", "RESPONSE_MEDIA_TYPE_ADDED":
		return fmt.Sprintf("Deploy support for %s on every server before clients request or send it.", ch.NewValue)
	case "RESPONSE_STATUS_REMOVED":
		return fmt.Sprintf("Preserve status %s until clients handle the replacement status and body.", ch.OldValue)
	case "ENDPOINT_ADDED", "GRPC_METHOD_ADDED", "GRPC_SERVICE_ADDED", "GQL_FIELD_ADDED", "REQUEST_FIELD_ADDED", "RESPONSE_FIELD_ADDED":
		return "Deploy support on all servers before clients rely on this addition."
	case "GQL_INPUT_ONEOF_ADDED":
		return "Before enabling @oneOf, update callers to supply exactly one non-null field. Declare any variable used for that field as non-null."
	case "GQL_INPUT_ONEOF_REMOVED":
		return "Remove @oneOf on every server before clients send multiple fields, an empty object or a null field."
	case "GQL_FIELD_REMOVED", "GQL_ENUM_VALUE_REMOVED":
		return "Restore this member and mark it @deprecated with a replacement. Check persisted queries before removal."
	case "GQL_ARG_ADDED_OPTIONAL", "GQL_INPUT_FIELD_ADDED_OPTIONAL":
		return "Deploy the accepting schema to every server before clients send this input."
	case "GQL_ARG_ADDED_REQUIRED", "GQL_INPUT_FIELD_ADDED_REQUIRED", "GQL_ARG_DEFAULT_REMOVED", "GQL_INPUT_FIELD_DEFAULT_REMOVED":
		return "Make this input nullable or supply a default that preserves the behavior of existing operations."
	case "GRPC_FIELD_INTEGER_WIDENED":
		return "Keep transmitted values within the old 32-bit range until every reader supports 64-bit values. Test both sides at the boundary."
	case "GRPC_REQUIRED_FIELD_ADDED":
		return "Add an optional field and handle missing values from older senders."
	case "GRPC_FIELD_NUMBER_CHANGED", "GRPC_FIELD_NUMBER_REUSED", "GRPC_FIELD_REMOVED":
		return "Keep the original field and tag. Allocate an unused tag for the replacement and reserve retired tags after migration."
	case "GRPC_FIELD_WIRE_TYPE_CHANGED", "GRPC_FIELD_CARDINALITY_CHANGED", "GRPC_FIELD_ONEOF_CHANGED":
		return "Preserve the old field encoding. Add a field with a new tag and support both during migration."
	case "GRPC_ENUM_VALUE_REMOVED", "GRPC_ENUM_NUMBER_CHANGED":
		return "Keep the original enum name and number. Use a fresh number for a new value."
	case "GRPC_PACKAGE_CHANGED", "GRPC_METHOD_INPUT_CHANGED", "GRPC_METHOD_OUTPUT_CHANGED", "GRPC_STREAMING_CHANGED":
		return "Keep serving the original RPC signature and publish the new method on a separate route."
	case "SLO_DEPRECATION_WINDOW_REMOVED", "SLO_DEPRECATION_WINDOW_SHORTENED":
		return "Honor the existing notice period and schedule retirement after consumers complete migration."
	case "SLO_IDEMPOTENCY_REMOVED":
		return "Keep deduplicating requests while callers update their retry policies."
	case "SLO_RATE_LIMIT_TIGHTENED":
		return "Retain the previous quota while callers implement throttling and backoff."
	}
	switch ch.Direction {
	case "slo":
		return "Keep the current guarantee until consumers verify that their budgets and timeouts tolerate the change."
	case "auth":
		return "Coordinate credential rollout and verify that each caller can authenticate before switching the requirement."
	case "request":
		return "Continue accepting existing request values. Introduce stricter validation on a versioned operation."
	case "response":
		return "Preserve the existing response shape. Expose the new representation separately while callers migrate."
	case "wire":
		return "Keep the existing protobuf definitions available while callers migrate to a versioned package."
	default:
		return "Keep the original operation or type available and deprecate it until callers migrate."
	}
}
