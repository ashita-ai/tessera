package openapi_test

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestNewClientsAndOlderServersWithDifferentEnumValues(t *testing.T) {
	const small = "{type: object, properties: {state: {type: string, enum: [new, done]}}}"
	const large = "{type: object, properties: {state: {type: string, enum: [new, running, done]}}}"
	old, next := composedDoc(small, large), composedDoc(large, small)
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
		t.Run(string(mode), func(t *testing.T) {
			diff := compareSchemas(t, old, next, mode)
			breaking := mode == domain.CompatForward || mode == domain.CompatFull
			if len(diff.Changes) != 2 || diff.IsBreaking != breaking {
				t.Fatalf("new callers reaching old servers: %+v", diff)
			}
			req, res := diff.Changes[0], diff.Changes[1]
			if req.Code != "REQUEST_ENUM_VALUE_ADDED" || req.NewValue != "running" || req.Direction != "request" || res.Code != "RESPONSE_ENUM_VALUE_REMOVED" || res.OldValue != "running" || res.Direction != "response" {
				t.Fatal(diff.Changes)
			}
			for _, ch := range diff.Changes {
				if breaking && !strings.Contains(ch.Suggestion, "running") {
					t.Fatalf("missing rollout instructions for %s", ch.Code)
				}
				if ch.FieldPath != "state" || ch.Operation != "POST /records" || (ch.Severity == domain.SeverityBreaking) != breaking {
					t.Fatal(ch)
				}
			}
			reverse := compareSchemas(t, next, old, mode)
			expansion := domain.SeverityWarning
			if mode == domain.CompatNone {
				expansion = domain.SeverityInfo
			}
			if len(reverse.Changes) != 2 || reverse.IsBreaking != (mode == domain.CompatBackward || mode == domain.CompatFull) || reverse.Changes[0].Code != "REQUEST_ENUM_VALUE_REMOVED" || reverse.Changes[1].Code != "RESPONSE_ENUM_VALUE_ADDED" || reverse.Changes[1].Severity != expansion {
				t.Fatalf("existing callers reaching new servers: %+v", reverse)
			}
		})
	}
}
