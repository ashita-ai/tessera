package engine_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/graphql"
	"github.com/ashita-ai/tessera/internal/engine/grpc"
)

func TestFinalizeDiffMigrationAdvice(t *testing.T) {
	for _, tc := range []struct {
		proto                 domain.Protocol
		code, direction, want string
	}{
		{domain.ProtocolOpenAPI, "RESPONSE_FIELD_REMOVED", "response", "currency"},
		{domain.ProtocolOpenAPI, "REQUEST_FIELD_ADDED_REQUIRED", "request", "omit"},
		{domain.ProtocolGRPC, "GRPC_FIELD_NUMBER_REUSED", "wire", "unused tag"},
		{domain.ProtocolGraphQL, "GQL_FIELD_REMOVED", "response", "@deprecated"},
		{domain.ProtocolGraphQL, "GQL_ARG_ADDED_REQUIRED", "request", "default"},
		{domain.ProtocolOpenAPI, "SLO_IDEMPOTENCY_REMOVED", "slo", "retry"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			input := []domain.DiffChange{{Code: tc.code, FieldPath: "currency", Direction: tc.direction, Severity: domain.SeverityBreaking}, {Severity: domain.SeverityInfo}}
			res := engine.FinalizeDiff(tc.proto, domain.CompatBackward, input)
			if !strings.Contains(res.Changes[0].Suggestion, tc.want) || res.Changes[1].Suggestion != "" {
				t.Fatalf("unexpected suggestions: %+v", res.Changes)
			}
			silent := engine.FinalizeDiff(tc.proto, domain.CompatNone, res.Changes)
			if silent.IsBreaking || silent.Changes[0].Suggestion != "" || res.Changes[0].Severity != domain.SeverityBreaking || input[0].Suggestion != "" {
				t.Fatal("disabled compatibility leaked advice or mutated a previous result")
			}
		})
	}
}

func TestDisabledCompatibilityIsInformational(t *testing.T) {
	result := engine.FinalizeDiff(domain.ProtocolOpenAPI, domain.CompatNone, []domain.DiffChange{{Severity: domain.SeverityWarning}, {Severity: domain.SeverityBreaking}})
	if result.InfoCount != 2 || result.WarningCount != 0 || result.IsBreaking || !strings.Contains(result.Summary, "disabled") {
		t.Fatalf("incorrect verdict: %+v", result)
	}
}

func TestUsageBudgetFallsBackWithoutPartialResults(t *testing.T) {
	roots := map[string][]string{}
	for i := 0; i < 1001; i++ {
		roots[fmt.Sprint(i)] = []string{"a"}
	}
	children := make([]string, 1000)
	for i := range children {
		children[i] = "a"
	}
	usage := engine.IndexTypeUsage(roots, map[string][]string{"a": children})
	if usage != nil {
		t.Fatal("partial index could hide affected callers")
	}
}

func TestNativeOperationDeploymentOrder(t *testing.T) {
	const messages = `syntax = "proto3"; package orders; message Order {}`
	const get = `service Orders { rpc Get(Order) returns (Order); }`
	for _, tc := range []struct {
		eng                 engine.ContractEngine
		code, old, next, op string
		methods             []string
	}{
		{grpcengine.New(), "GRPC_METHOD", messages + get, messages + `service Orders { rpc Get(Order) returns (Order); rpc Add(Order) returns (Order); }`, "orders.Orders/Add", nil},
		{grpcengine.New(), "GRPC_SERVICE", messages + get, messages + get + `service Billing { rpc Tax(Order) returns (Order); rpc Bill(Order) returns (Order); }`, "", []string{"orders.Billing/Bill", "orders.Billing/Tax"}},
		{graphqlengine.New(), "GQL_FIELD", "type Query { order: String }", "type Query { order: String total: Int }", "Query.total", nil},
	} {
		t.Run(tc.code, func(t *testing.T) {
			for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
				check := func(old, next, suffix string, breaks bool) {
					t.Helper()
					res, err := tc.eng.Diff(old, next, mode)
					if err != nil || len(res.Changes) != 1 || res.IsBreaking != breaks {
						t.Fatalf("%s %s: %+v, %v", mode, suffix, res, err)
					}
					ch := res.Changes[0]
					if ch.Code != tc.code+suffix || ch.Operation != tc.op || !slices.Equal(ch.AffectedOperations, tc.methods) || (ch.Suggestion != "") != breaks {
						t.Fatalf("%s %s: %+v", mode, suffix, ch)
					}
				}
				check(tc.old, tc.next, "_ADDED", mode == domain.CompatForward || mode == domain.CompatFull)
				check(tc.next, tc.old, "_REMOVED", mode == domain.CompatBackward || mode == domain.CompatFull)
			}
		})
	}
}
