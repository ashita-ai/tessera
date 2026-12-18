package coordinator

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Consumers need to know what to check in their callers. DiffChange.Suggestion
// separately describes compatibility options for the producer.
func consumerAction(ch *domain.DiffChange) string {
	field := ch.FieldPath
	if field == "" {
		field = ch.Path
	}
	switch ch.Code {
	case "REQUEST_PATTERN_ADDED":
		return fmt.Sprintf("Check values sent in %q against %s, including stored requests and retries.", field, ch.NewValue)
	case "RESPONSE_PATTERN_REMOVED":
		return fmt.Sprintf("Test a %q value outside %s and update client validators.", field, ch.OldValue)
	case "REQUEST_UNIQUE_ITEMS_ADDED":
		return fmt.Sprintf("Check %q for repeated entries before sending. Confirm whether duplicates carry meaning.", field)
	case "RESPONSE_UNIQUE_ITEMS_REMOVED":
		return fmt.Sprintf("Test repeated entries in %q and check for double counting or duplicate writes.", field)
	case "REQUEST_ADDITIONAL_PROPERTIES_FORBIDDEN":
		return "Check request builders and remove undeclared keys, including those supplied by middleware."
	case "RESPONSE_ADDITIONAL_PROPERTIES_ALLOWED", "RESPONSE_CLOSED_FIELD_ADDED":
		return "Test strict response decoders with an extra key and update any closed object validators."
	case "BASELINE_UNREADABLE":
		return "Compare the complete replacement with your deployed client. Test every operation you use before approving."
	case "RESPONSE_FIELD_REMOVED":
		return fmt.Sprintf("Remove reads of %q or agree on a replacement. Test with a response that omits the field.", field)
	case "RESPONSE_FIELD_MADE_OPTIONAL", "RESPONSE_MADE_NULLABLE":
		return fmt.Sprintf("Handle a missing or null %q and test the fallback in your response parser.", field)
	case "RESPONSE_STATUS_REMOVED":
		return fmt.Sprintf("Update the client branch for HTTP %s and test how it handles the remaining success responses.", ch.OldValue)
	case "REQUEST_FIELD_ADDED_REQUIRED", "REQUEST_FIELD_MADE_REQUIRED", "REQUEST_PARAM_ADDED_REQUIRED", "REQUEST_PARAM_MADE_REQUIRED":
		return fmt.Sprintf("Send %q on every request, including retries. Test a request from each caller.", field)
	case "REQUEST_BODY_MADE_OPTIONAL", "REQUEST_PARAM_MADE_OPTIONAL", "REQUEST_FIELD_MADE_OPTIONAL":
		return fmt.Sprintf("Keep sending %q until every server accepts requests without it.", field)
	case "RESPONSE_FIELD_MADE_REQUIRED":
		return fmt.Sprintf("Keep handling missing %q until every server guarantees the field.", field)
	case "REQUEST_MEDIA_TYPE_ADDED", "RESPONSE_MEDIA_TYPE_ADDED":
		return fmt.Sprintf("Keep using the previous format until every server supports %q.", ch.NewValue)
	case "GRPC_SERVICE_ADDED", "GRPC_METHOD_ADDED", "GQL_FIELD_ADDED":
		return "Wait for the new operation or field to reach every server before using it in clients."
	case "REQUEST_MEDIA_TYPE_REMOVED":
		return fmt.Sprintf("Replace %q in Content-Type and serialize the request in a supported format.", ch.OldValue)
	case "RESPONSE_MEDIA_TYPE_REMOVED":
		return fmt.Sprintf("Check clients requesting %q. Update Accept and test decoding an available response format.", ch.OldValue)
	case "REQUEST_BODY_MADE_REQUIRED":
		return "Check for requests without a body and update each caller to send a valid payload."
	case "REQUEST_ENUM_VALUE_REMOVED":
		return fmt.Sprintf("Stop sending %q for %q. Test queued and retried requests for the retired value.", ch.OldValue, field)
	case "REQUEST_FIELD_REMOVED":
		return fmt.Sprintf("Remove %q from request builders and update request fixtures.", field)
	case "ENDPOINT_REMOVED", "GRPC_METHOD_REMOVED", "GRPC_SERVICE_REMOVED":
		return "Move callers to a supported operation. Verify the old operation receives no more calls before approving."
	case "AUTH_REQUIREMENT_ADDED", "AUTH_REQUIREMENTS_CHANGED", "SLO_AUTH_SCHEME_CHANGED":
		return "Check the client's credentials and permissions. Verify authenticated requests against the proposed policy."
	case "SLO_IDEMPOTENCY_REMOVED":
		return "Review automatic retries and add duplicate protection before retrying writes."
	case "SLO_RATE_LIMIT_TIGHTENED", "SLO_RATE_LIMIT_ADDED":
		return "Compare peak request rates with the new quota and test throttling and retry backoff."
	case "SLO_DEPRECATION_WINDOW_REMOVED", "SLO_DEPRECATION_WINDOW_SHORTENED":
		return "Confirm the migration can finish within the new notice period or request a later retirement date."
	case "GQL_INPUT_ONEOF_ADDED":
		return fmt.Sprintf("Supply exactly one non-null field in %s. Declare variables used for that field as non-null and test saved queries.", field)
	case "GQL_INPUT_ONEOF_REMOVED":
		return fmt.Sprintf("Keep sending exactly one non-null field in %s until every server has removed @oneOf.", field)
	case "GQL_FIELD_REMOVED":
		return fmt.Sprintf("Remove %q from queries and fragments. Validate persisted operations against the proposed schema.", ch.Path)
	case "GQL_ROOT_CHANGED":
		return fmt.Sprintf("Check root fragments on %s and __typename comparisons. Validate persisted operations against the new %s root.", ch.OldValue, ch.NewValue)
	case "GQL_ROOT_REMOVED":
		return fmt.Sprintf("Move operations off the %s root and verify no persisted queries use it.", ch.OldValue)
	case "GQL_ROOT_ADDED":
		return fmt.Sprintf("Wait for all servers to expose the %s root before enabling its operations.", ch.NewValue)
	case "GQL_INTERFACE_IMPLEMENTATION_REMOVED":
		return fmt.Sprintf("Check fragment spreads on %s and validate generated clients and persisted queries against the proposed schema.", ch.OldValue)
	case "GQL_INTERFACE_IMPLEMENTATION_ADDED":
		return fmt.Sprintf("Handle the new concrete type in %s results. Test __typename branches and regenerate client types.", ch.NewValue)
	case "GQL_ARG_ADDED_OPTIONAL", "GQL_INPUT_FIELD_ADDED_OPTIONAL":
		return fmt.Sprintf("Omit %q until all servers accept it. Test the operation against both versions.", ch.Path)
	case "GQL_ARG_ADDED_REQUIRED", "GQL_INPUT_FIELD_ADDED_REQUIRED", "GQL_ARG_DEFAULT_REMOVED", "GQL_INPUT_FIELD_DEFAULT_REMOVED":
		return fmt.Sprintf("Supply %q explicitly. Validate variable payloads and persisted operations.", ch.Path)
	case "GRPC_FIELD_INTEGER_WIDENED":
		switch ch.Direction {
		case "response":
			return fmt.Sprintf("Regenerate the client and test that %q preserves 64-bit values outside the previous range, including in storage.", field)
		case "request":
			return fmt.Sprintf("Keep %q within the old 32-bit range until every server can read 64-bit values. Check retries and queued requests.", field)
		default:
			return fmt.Sprintf("Upgrade readers of %q before sending values outside the old 32-bit range. Test a round trip with the regenerated client.", field)
		}
	case "GRPC_FIELD_NUMBER_CHANGED", "GRPC_FIELD_NUMBER_REUSED", "GRPC_FIELD_WIRE_TYPE_CHANGED":
		return fmt.Sprintf("Test old and new bindings against the same serialized %q values in both directions. Block rollout if decoding changes.", ch.Path)
	}
	switch ch.Direction {
	case "wire":
		return "Regenerate client bindings and test both old and new messages during a rolling upgrade."
	case "slo":
		return "Check timeout and error budgets against the revised guarantee. Test how the caller handles degraded service."
	case "request":
		return fmt.Sprintf("Update request validation for %q and test existing payloads against the new contract.", field)
	case "response":
		return fmt.Sprintf("Update response handling for %q and verify it with old and new payloads.", field)
	default:
		return fmt.Sprintf("Check callers of %q against the proposed contract and verify the migration before approval.", ch.Path)
	}
}

// Duplicate edges can match the same break. Keep a stable order regardless
// of the order in which observations or declarations arrived.
// Merge multiple reasons for the same step. A concrete call or declaration
// takes precedence over a general service link, independent of row order.
type stepEvidence struct {
	specific bool
	site     string
}

func sortedSteps(steps map[domain.MigrationStep]stepEvidence) []domain.MigrationStep {
	out := make([]domain.MigrationStep, 0, len(steps))
	for step, evidence := range steps {
		step.NeedsUsageCheck = !evidence.specific
		step.CallSite = evidence.site
		out = append(out, step)
	}
	slices.SortFunc(out, func(a, b domain.MigrationStep) int {
		return cmp.Or(cmp.Compare(a.InterfaceName, b.InterfaceName), cmp.Compare(a.Operation, b.Operation),
			cmp.Compare(a.Path, b.Path), cmp.Compare(a.FieldPath, b.FieldPath), cmp.Compare(a.Code, b.Code),
			cmp.Compare(a.Message, b.Message), cmp.Compare(a.Action, b.Action), cmp.Compare(a.UnresolvedDependencyID, b.UnresolvedDependencyID))
	})
	return out
}
