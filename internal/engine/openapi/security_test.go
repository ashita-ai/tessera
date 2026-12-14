package openapi_test

import (
	"fmt"
	"strings"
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

// GET inherits the global alternatives. PUT requires both credentials.
// The remaining operations opt out or use a different scheme.
func credentialDoc(definition string) string {
	return fmt.Sprintf(`openapi: 3.1.0
info: {title: Records, version: '1'}
components:
  securitySchemes:
    Client: {$ref: '#/components/securitySchemes/Key'}
    Key: %s
    Session: {type: apiKey, in: cookie, name: session}
security: [{Client: []}, {Session: []}]
paths:
  /records:
    get: {responses: {'200': {description: ok}}}
    put: {security: [{Client: [], Session: []}], responses: {'200': {description: ok}}}
    post: {security: [{Session: []}], responses: {'200': {description: ok}}}
    patch: {security: [{Client: []}, {}], responses: {'200': {description: ok}}}
    delete: {security: [], responses: {'200': {description: ok}}}
`, definition)
}

func TestSecuritySchemeTransport(t *testing.T) {
	const header = "{type: apiKey, in: header, name: X-Key}"
	for _, tc := range []struct{ name, before, after, from, to string }{
		{"rename", header, "{type: apiKey, in: header, name: X-Client}", "X-Key", "X-Client"},
		{"relocate", header, "{type: apiKey, in: query, name: X-Key}", "header", "query"},
		{"query case", "{type: apiKey, in: query, name: key}", "{type: apiKey, in: query, name: Key}", `"key"`, `"Key"`},
		{"cookie case", "{type: apiKey, in: cookie, name: key}", "{type: apiKey, in: cookie, name: Key}", `"key"`, `"Key"`},
		{"HTTP scheme", "{type: http, scheme: basic}", "{type: http, scheme: bearer}", "Client (HTTP basic)", "Client (HTTP bearer)"},
		{"kind", header, "{type: mutualTLS}", "apiKey", "mutualTLS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
				before, after := credentialDoc(tc.before), credentialDoc(tc.after)
				d := compareSchemas(t, before, after, mode)
				if len(d.Changes) != 2 || d.IsBreaking != (mode != domain.CompatNone) {
					t.Fatalf("%s: %+v", mode, d)
				}
				for i, op := range []string{"GET /records", "PUT /records"} {
					ch := d.Changes[i]
					if ch.Code != "AUTH_REQUIREMENTS_CHANGED" || ch.Direction != "auth" || ch.Operation != op ||
						!strings.Contains(ch.OldValue, tc.from) || !strings.Contains(ch.NewValue, tc.to) ||
						(ch.Severity == domain.SeverityBreaking) != (mode != domain.CompatNone) ||
						(ch.Suggestion != "") != (mode != domain.CompatNone) {
						t.Errorf("%s on %s: %+v", mode, op, ch)
					}
				}
			}
		})
	}
}

func TestSecurityTransportEquivalence(t *testing.T) {
	const header = "{type: apiKey, in: header, name: X-Key}"
	doc := credentialDoc(header)
	inline := strings.Replace(doc, "{$ref: '#/components/securitySchemes/Key'}", header, 1)
	for _, pair := range [][2]string{
		{doc, credentialDoc("{type: apiKey, in: header, name: x-key, description: renamed}")},
		{doc, strings.Replace(inline, "Key: "+header, "Key: {type: http, scheme: digest}", 1)},
		{credentialDoc("{type: http, scheme: Bearer}"), credentialDoc("{type: http, scheme: bearer, bearerFormat: JWT}")},
	} {
		if d := compareSchemas(t, pair[0], pair[1], domain.CompatFull); len(d.Changes) != 0 {
			t.Fatalf("unchanged client credentials produced changes: %+v", d.Changes)
		}
	}
}

func TestSecurityTransportRespectsAlternativeCoverage(t *testing.T) {
	doc := func(key, policy string) string {
		return fmt.Sprintf(`openapi: 3.0.3
info: {title: Records, version: '1'}
components:
  securitySchemes:
    Client: {type: apiKey, in: header, name: %s}
    Access:
      type: oauth2
      flows:
        clientCredentials: {tokenUrl: /token, scopes: {read: Read records}}
paths:
  /records:
    get: {security: %s, responses: {'200': {description: ok}}}
`, key, policy)
	}
	const both = "[{Access: [read], Client: []}]"
	const alternative = "[{Access: [read]}, {Access: [read], Client: []}]"
	strict, relaxed := doc("X-Key", both), doc("X-Client", alternative)
	for _, mode := range []domain.CompatibilityMode{domain.CompatBackward, domain.CompatForward, domain.CompatFull} {
		forward := compareSchemas(t, strict, relaxed, mode)
		reverse := compareSchemas(t, relaxed, strict, mode)
		if forward.IsBreaking != (mode != domain.CompatBackward) || reverse.IsBreaking != (mode != domain.CompatForward) {
			t.Fatalf("%s: changing a redundant credential blocked a valid grant: %+v / %+v", mode, forward, reverse)
		}
	}
	if d := compareSchemas(t, relaxed, doc("X-Key", alternative), domain.CompatFull); len(d.Changes) != 0 {
		t.Fatalf("redundant alternative changed the effective requirements: %+v", d.Changes)
	}
}

func TestSwaggerSecuritySchemeTransport(t *testing.T) {
	const swagger = "swagger: '2.0'\nsecurityDefinitions:\n  Client: "
	const openapi3 = "openapi: 3.0.3\ncomponents:\n  securitySchemes:\n    Client: "
	const endpoints = "\ninfo: {title: Records, version: '1'}\nsecurity: [{Client: []}]\npaths: {/records: {get: {responses: {'200': {description: ok}}}}}"
	basic := swagger + "{type: basic}" + endpoints
	if d := compareSchemas(t, basic, openapi3+"{type: http, scheme: Basic}"+endpoints, domain.CompatFull); len(d.Changes) != 0 {
		t.Fatal(d.Changes)
	}
	key := swagger + "{type: apiKey, in: header, name: X-Key}" + endpoints
	if d := compareSchemas(t, key, strings.Replace(key, "X-Key", "X-Token", 1), domain.CompatBackward); d.BreakingCount != 1 {
		t.Fatalf("missed Swagger header change: %+v", d.Changes)
	}
}

func TestSecuritySchemeValidation(t *testing.T) {
	for _, invalid := range []string{
		"{type: apiKey, in: header}", "{type: apiKey, name: X-Key}", "{type: http}",
		"{$ref: '#/components/securitySchemes/Client'}", "{$ref: '#/missing'}", "{$ref: 'other.yaml#/Key'}",
	} {
		if _, err := openapi.New().Parse(credentialDoc(invalid)); err == nil || !strings.Contains(err.Error(), "Client") {
			t.Errorf("missing error on %s: %v", invalid, err)
		}
	}
}
