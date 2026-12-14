package openapi_test

import (
	"fmt"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestSecurityAlternatives(t *testing.T) {
	doc := func(security string) string {
		return fmt.Sprintf(`openapi: 3.0.3
security: %s
paths:
  /orders:
    get: {responses: {}}
    post: {security: [], responses: {}}
`, security)
	}
	const original = "[{oauth: [read]}, {apiKey: []}]"
	for _, tc := range []struct {
		name, next        string
		backward, forward bool
	}{
		{"reordered", "[{apiKey: []}, {oauth: [read]}]", false, false},
		{"redundant alternative", "[{apiKey: []}, {oauth: [read]}, {oauth: [write, read]}]", false, false},
		{"additional scope", "[{apiKey: []}, {oauth: [write, read]}]", true, false},
		{"lost alternative", "[{oauth: [read]}]", true, false},
		{"simultaneous credentials", "[{apiKey: [], oauth: [read]}]", true, false},
		{"replacement", "[{bearer: []}]", true, true},
		{"public", "[{}, {oauth: [read]}]", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for mode, breaking := range map[domain.CompatibilityMode]bool{domain.CompatBackward: tc.backward, domain.CompatForward: tc.forward, domain.CompatFull: tc.backward || tc.forward} {
				diff, err := openapi.New().Diff(doc(original), doc(tc.next), mode)
				if err != nil || diff.IsBreaking != breaking {
					t.Fatalf("%s: %+v, %v", mode, diff, err)
				}
				if !tc.backward && !tc.forward {
					if len(diff.Changes) != 0 {
						t.Fatalf("equivalent policies produced changes: %+v", diff)
					}
					continue
				}
				if len(diff.Changes) != 1 {
					t.Fatalf("operation override ignored: %+v", diff)
				}
				ch := diff.Changes[0]
				if ch.Code != "AUTH_REQUIREMENTS_CHANGED" || ch.Operation != "GET /orders" || ch.OldValue != "apiKey OR oauth[read]" || ch.NewValue == "" || (breaking && ch.Suggestion == "") {
					t.Fatalf("incomplete authentication finding: %+v", ch)
				}
			}
		})
	}
	for _, invalid := range []string{"oauth", "[oauth]", "[{oauth: read}]", "[{oauth: [true]}]"} {
		if _, err := openapi.New().Parse(doc(invalid)); err == nil {
			t.Errorf("invalid security policy accepted: %s", invalid)
		}
	}
}
