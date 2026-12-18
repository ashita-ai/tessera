package localreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/mcp"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonResponse(status int, body any) *http.Response {
	raw, _ := json.Marshal(body)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(raw)),
	}
}

func rawResponse(status int, body string, headers http.Header) *http.Response {
	if headers == nil {
		headers = http.Header{}
	}
	return &http.Response{
		StatusCode: status,
		Header:     headers,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestValidateServerURL(t *testing.T) {
	valid := []struct {
		in, want string
	}{
		{"http://localhost:9440", "http://localhost:9440"},
		{"http://127.0.0.1:9440/", "http://127.0.0.1:9440"},
		{"http://10.0.0.5:8080/tessera/", "http://10.0.0.5:8080/tessera"},
		{"https://tessera.internal///", "https://tessera.internal"},
		{"HTTPS://[::1]:9440/", "https://[::1]:9440"},
	}
	for _, tc := range valid {
		got, err := ValidateServerURL(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ValidateServerURL(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	const canary = "SECRET-CRED-CANARY"
	invalid := []string{
		"",
		"   ",
		"ftp://tessera.internal",
		"file:///etc/passwd",
		"http://",
		"https://user:" + canary + "@tessera.internal",
		"https://tessera.internal?token=" + canary,
		"https://tessera.internal#" + canary,
		"https://tessera.internal\r\nX-Injected: 1",
		"https://tessera.internal\x00",
		" https://tessera.internal",
	}
	for _, raw := range invalid {
		if got, err := ValidateServerURL(raw); err == nil {
			t.Errorf("ValidateServerURL(%q) unexpectedly succeeded: %q", raw, got)
		} else if strings.Contains(err.Error(), canary) {
			t.Errorf("ValidateServerURL(%q) leaked secret in error: %v", raw, err)
		}
	}
}

const serverBridgeOrdersSpec = `openapi: 3.0.3
info: {title: Orders, version: "1.0.0"}
paths:
  /orders/{id}:
    get:
      responses:
        '200':
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties:
                  id: {type: string}
                  currency: {type: string}
                  item:
                    type: object
                    properties:
                      sku: {type: string}
`

func TestServerBridgeDeclaredUsedFieldsObservedAndSeparateRows(t *testing.T) {
	p := newRangeFixture(t)
	const specPath = "services/orders/openapi.yaml"
	p.write(specPath, serverBridgeOrdersSpec)
	// billing ALSO has a local static call so we verify local_static and server_declared never collapse!
	p.write("services/billing/client.ts", "fetch('/orders/42')\n")
	p.save()

	// Remove "currency" from response.
	p.write(specPath, strings.Replace(serverBridgeOrdersSpec, "                  currency: {type: string}\n", "", 1))

	const canaryKey = "tsr_CANARY_KEY_987654321"
	var seenMethods []string
	var seenAPIKey string
	var seenUA string
	var seenAccept string

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seenMethods = append(seenMethods, req.Method)
		seenAPIKey = req.Header.Get("X-API-Key")
		seenUA = req.Header.Get("User-Agent")
		seenAccept = req.Header.Get("Accept")
		switch req.URL.Path {
		case "/api/v1/services":
			if req.URL.Query().Get("q") == "orders" {
				return jsonResponse(200, map[string]any{
					"services": []domain.Service{{ID: "svc-orders", Name: "orders", Environment: "production"}},
				}), nil
			}
			return jsonResponse(200, map[string]any{"services": []domain.Service{}}), nil
		case "/api/v1/dependencies":
			return jsonResponse(200, map[string]any{
				"dependencies": []domain.ServiceDependency{
					{
						ConsumerServiceName: "billing",
						ProducerServiceName: "orders",
						OperationKey:        "GET /orders/{id}",
						Source:              domain.SourceDeclared,
						CallCount:           1729, // Legacy counter on a declaration cannot substantiate traffic.
						Status:              domain.DepActive,
						UsedFields:          []string{"currency", "id"},
					},
					{
						ConsumerServiceName:  "analytics",
						ProducerServiceName:  "orders",
						OperationKey:         "GET /orders/12345",
						ContractOperationKey: "GET /orders/{id}",
						Source:               domain.SourceOTLP,
						Status:               domain.DepActive,
						CallCount:            4200,
					},
					{
						ConsumerServiceName: "reporting",
						ProducerServiceName: "orders",
						OperationKey:        "GET /orders/{id}",
						Source:              domain.SourceDeclared,
						Status:              domain.DepActive,
						UsedFields:          []string{"id"}, // does NOT include currency — must NOT suppress!
					},
					{
						ConsumerServiceName: "rejected-svc",
						ProducerServiceName: "orders",
						OperationKey:        "GET /orders/{id}",
						Source:              domain.SourceDeclared,
						Status:              domain.DepRejected, // must be skipped!
					},
					{
						ConsumerServiceName: "bad consumer\r\n",
						ProducerServiceName: "orders",
						OperationKey:        "GET /orders/{id}",
						Source:              domain.SourceDeclared,
						Status:              domain.DepActive,
					},
				},
			}), nil
		default:
			return rawResponse(404, "not found", nil), nil
		}
	})

	report, err := Review(t.Context(), p.dir, Options{
		Base:    "HEAD",
		Callers: true,
		Routes:  true,
		Server: &ServerConfig{
			URL:         "https://tessera.internal/",
			APIKey:      canaryKey,
			Environment: "production",
			HTTPClient:  &http.Client{Transport: rt},
		},
	})
	if err != nil {
		t.Fatalf("Review failed: %v", err)
	}
	for _, m := range seenMethods {
		if m != http.MethodGet {
			t.Fatalf("expected GET only, saw %q", m)
		}
	}
	if seenAPIKey != canaryKey || seenUA != "tessera-cli" || seenAccept != "application/json" {
		t.Fatalf("headers: key=%q ua=%q accept=%q", seenAPIKey, seenUA, seenAccept)
	}
	if report.ServerScan == nil || report.ServerScan.Status != "ok" || report.ServerScan.ProducersMatched != 1 || report.ServerScan.ConsumersFound != 3 {
		t.Fatalf("unexpected ServerScan: %+v", report.ServerScan)
	}

	brief, err := report.Brief(BriefPage{Limit: 5}, false)
	if err != nil {
		t.Fatalf("Brief failed: %v", err)
	}
	if brief.Coverage.ServerConsumers != "ok" || brief.Gate != "fail" || brief.Status != "breaking" {
		t.Fatalf("unexpected brief header: %+v", brief)
	}
	// Page full evidence for the finding so we inspect all rows.
	detail, err := report.Brief(BriefPage{Limit: 10, ID: brief.Findings[0].ID}, false)
	if err != nil {
		t.Fatalf("detail Brief failed: %v", err)
	}
	f := detail.Findings[0]
	if f.priority != declaredFieldBreak {
		t.Fatalf("expected declaredFieldBreak priority, got %d", f.priority)
	}
	if !strings.Contains(f.Action, "billing") || !strings.Contains(f.Action, "currency") {
		t.Fatalf("expected targeted migration action for billing/currency, got %q", f.Action)
	}
	// Verify ranking: declared (billing server_declared) -> server_observed (analytics) -> remaining (reporting, billing local_static).
	if len(f.Evidence) != 4 {
		t.Fatalf("expected 4 separate evidence rows (billing server_declared, analytics server_observed, reporting server_declared, billing local_static), got %d: %+v", len(f.Evidence), f.Evidence)
	}
	if f.Evidence[0].Consumer != "billing" || f.Evidence[0].Provenance != ProvenanceServerDeclared || f.Evidence[0].FieldUsage != "declared" || f.Evidence[0].ObservedCalls != 0 {
		t.Fatalf("expected billing server_declared first: %+v", f.Evidence[0])
	}
	if f.Evidence[1].Consumer != "analytics" || f.Evidence[1].Provenance != ProvenanceServerObserved || f.Evidence[1].ObservedCalls != 4200 || f.Evidence[1].Operation != "GET /orders/{id}" {
		t.Fatalf("expected analytics server_observed second: %+v", f.Evidence[1])
	}
	foundReporting := false
	foundLocalBilling := false
	for _, e := range f.Evidence {
		if e.Consumer == "rejected-svc" {
			t.Fatalf("rejected dependency was not skipped: %+v", e)
		}
		if e.Consumer == "reporting" && e.Provenance == ProvenanceServerDeclared && e.FieldUsage == "unverified" {
			foundReporting = true
		}
		if e.Consumer == "billing" && e.Provenance == ProvenanceLocalStatic && e.Call == "services/billing/client.ts:1" {
			foundLocalBilling = true
		}
	}
	if !foundReporting {
		t.Fatalf("reporting consumer with non-matching used_fields was suppressed: %+v", f.Evidence)
	}
	if !foundLocalBilling {
		t.Fatalf("billing local_static row was collapsed with server_declared: %+v", f.Evidence)
	}

	// Verify Markdown renders provenance, observed_calls, used_fields and server coverage column.
	md := brief.Markdown()
	for _, want := range []string{
		"| Server consumers |",
		"`server_declared`",
		"`server_observed`",
		"observed calls: 4200",
		"used fields: `currency`, `id`",
		"field usage: `declared`",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}

	// Canary must never appear in any output!
	reportJSON, _ := json.Marshal(report)
	briefJSON, _ := json.Marshal(brief)
	if strings.Contains(string(reportJSON), canaryKey) || strings.Contains(string(briefJSON), canaryKey) || strings.Contains(md, canaryKey) {
		t.Fatal("API key canary leaked into output")
	}
}

func TestServerBridgeNestedFieldPrefixAndWildcardSemantics(t *testing.T) {
	p := newRangeFixture(t)
	const specPath = "services/orders/openapi.yaml"
	p.write(specPath, serverBridgeOrdersSpec)
	p.save()

	// Remove "item" object property (so used_fields: ["item.sku"] should match via prefix!).
	withoutItem := strings.Split(serverBridgeOrdersSpec, "                  item:")[0]
	p.write(specPath, withoutItem)

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/v1/services":
			return jsonResponse(200, map[string]any{
				"services": []domain.Service{{ID: "svc-orders", Name: "orders"}},
			}), nil
		case "/api/v1/dependencies":
			return jsonResponse(200, map[string]any{
				"dependencies": []domain.ServiceDependency{
					{
						ConsumerServiceName: "warehouse",
						ProducerServiceName: "orders",
						OperationKey:        "GET /orders/{id}",
						Source:              domain.SourceDeclared,
						Status:              domain.DepActive,
						UsedFields:          []string{"item.sku"},
					},
					{
						ConsumerServiceName: "gateway",
						ProducerServiceName: "orders",
						OperationKey:        "*",
						Source:              domain.SourceDeclared,
						Status:              domain.DepActive,
						UsedFields:          []string{"item"}, // wildcard must stay FieldUsage="unverified"!
					},
					{
						ConsumerServiceName: "mystery-otlp",
						ProducerServiceName: "orders",
						OperationKey:        "*",
						Source:              domain.SourceOTLP,
						Status:              domain.DepActive,
						CallCount:           99,
					},
					{
						ConsumerServiceName: "mystery-static",
						ProducerServiceName: "orders",
						OperationKey:        "*",
						Source:              domain.SourceStatic,
						Status:              domain.DepActive,
					},
				},
			}), nil
		}
		return rawResponse(404, "", nil), nil
	})

	report, err := Review(t.Context(), p.dir, Options{
		Base: "HEAD",
		Server: &ServerConfig{
			URL:        "http://127.0.0.1:9440",
			HTTPClient: &http.Client{Transport: rt},
		},
	})
	if err != nil {
		t.Fatalf("Review failed: %v", err)
	}
	brief, err := report.Brief(BriefPage{Limit: 10}, false)
	if err != nil {
		t.Fatalf("Brief failed: %v", err)
	}
	if len(brief.Findings) != 1 {
		t.Fatalf("expected 1 finding, got %+v", brief.Findings)
	}
	f := brief.Findings[0]
	if len(f.Evidence) != 2 {
		t.Fatalf("expected exactly 2 matched rows (warehouse + gateway), got %+v", f.Evidence)
	}
	if f.Evidence[0].Consumer != "warehouse" || f.Evidence[0].FieldUsage != "declared" {
		t.Fatalf("nested field prefix did not match: %+v", f.Evidence[0])
	}
	if f.Evidence[1].Consumer != "gateway" || f.Evidence[1].Operation != "*" || f.Evidence[1].FieldUsage != "unverified" {
		t.Fatalf("declared wildcard must match with FieldUsage=unverified: %+v", f.Evidence[1])
	}
	// Observed/static wildcards must NOT appear as exact matches, and must add ONE unknown note.
	wildcardCount := 0
	for _, u := range brief.Unknowns {
		if u == serverWildcardUnknownNote {
			wildcardCount++
		}
	}
	if wildcardCount != 1 {
		t.Fatalf("expected exactly 1 wildcard unknown note, got %d in %v", wildcardCount, brief.Unknowns)
	}
}

func TestServerBridgeZeroNetworkCallsOnCleanDiff(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/orders/openapi.yaml", serverBridgeOrdersSpec)
	p.save()

	var calls atomic.Int32
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return rawResponse(500, "should not be called", nil), nil
	})

	report, err := Review(t.Context(), p.dir, Options{
		Base:    "HEAD",
		Callers: true,
		Routes:  true,
		Server: &ServerConfig{
			URL:        "https://tessera.internal",
			HTTPClient: &http.Client{Transport: rt},
		},
	})
	if err != nil {
		t.Fatalf("Review failed: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 network calls on clean diff, got %d", calls.Load())
	}
	if report.ServerScan != nil {
		t.Fatalf("expected nil ServerScan on clean diff, got %+v", report.ServerScan)
	}
}

func TestServerBridgeMultiEnvironmentAndUnregisteredService(t *testing.T) {
	p := newRangeFixture(t)
	const specPath = "services/orders/openapi.yaml"
	p.write(specPath, serverBridgeOrdersSpec)
	p.save()
	p.write(specPath, strings.Replace(serverBridgeOrdersSpec, "                  currency: {type: string}\n", "", 1))

	t.Run("multi_env_ambiguity", func(t *testing.T) {
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/api/v1/services" {
				env := req.URL.Query().Get("environment")
				if env == "prod" {
					return jsonResponse(200, map[string]any{
						"services": []domain.Service{{ID: "svc-prod", Name: "orders", Environment: "prod"}},
					}), nil
				}
				return jsonResponse(200, map[string]any{
					"services": []domain.Service{
						{ID: "svc-dev", Name: "orders", Environment: "dev"},
						{ID: "svc-prod", Name: "orders", Environment: "prod"},
					},
				}), nil
			}
			return jsonResponse(200, map[string]any{"dependencies": []domain.ServiceDependency{}}), nil
		})

		report, err := Review(t.Context(), p.dir, Options{
			Base: "HEAD",
			Server: &ServerConfig{
				URL:        "https://tessera.internal",
				HTTPClient: &http.Client{Transport: rt},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.ServerScan == nil || report.ServerScan.Status != "not_found" {
			t.Fatalf("unexpected ServerScan: %+v", report.ServerScan)
		}
		wantGap := `Multiple environments match "orders" on the Tessera server. Pass --environment to select one.`
		if len(report.ServerScan.Gaps) != 1 || report.ServerScan.Gaps[0] != wantGap {
			t.Fatalf("got gaps %v, want [%q]", report.ServerScan.Gaps, wantGap)
		}

		// With --environment prod, resolves cleanly.
		reportProd, err := Review(t.Context(), p.dir, Options{
			Base: "HEAD",
			Server: &ServerConfig{
				URL:         "https://tessera.internal",
				Environment: "prod",
				HTTPClient:  &http.Client{Transport: rt},
			},
		})
		if err != nil || reportProd.ServerScan == nil || reportProd.ServerScan.Status != "ok" || reportProd.ServerScan.ProducersMatched != 1 {
			t.Fatalf("expected prod match, got %+v, %v", reportProd.ServerScan, err)
		}
	})

	t.Run("unregistered_service", func(t *testing.T) {
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return jsonResponse(200, map[string]any{"services": []domain.Service{}}), nil
		})
		report, err := Review(t.Context(), p.dir, Options{
			Base: "HEAD",
			Server: &ServerConfig{
				URL:        "https://tessera.internal",
				HTTPClient: &http.Client{Transport: rt},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		wantGap := `Service "orders" is not registered on the Tessera server.`
		if report.ServerScan == nil || len(report.ServerScan.Gaps) != 1 || report.ServerScan.Gaps[0] != wantGap {
			t.Fatalf("got %+v, want gap %q", report.ServerScan, wantGap)
		}
	})
}

func TestServerBridgeFailOpenAndCanaryRedaction(t *testing.T) {
	p := newRangeFixture(t)
	// Use a removed HTTP route (non-breaking without --freeze) so we can verify
	// that server failures NEVER fail GateError and NEVER set Brief.Status = "incomplete"!
	const routeFile = "services/orders/routes.ts"
	p.write(routeFile, "app.get('/orders/:id', handler)\n")
	p.save()
	p.write(routeFile, "app.get('/health', handler)\n")

	const canary = "SECRET_CANARY_TOKEN_XYZ"
	cases := []struct {
		name    string
		rt      roundTripFunc
		wantGap string
	}{
		{
			name: "unreachable",
			rt: func(req *http.Request) (*http.Response, error) {
				return nil, errors.New("dial tcp: refused secret=" + canary)
			},
			wantGap: "Could not reach the Tessera server",
		},
		{
			name: "http_401",
			rt: func(req *http.Request) (*http.Response, error) {
				return rawResponse(401, "invalid key "+canary, nil), nil
			},
			wantGap: "HTTP 401",
		},
		{
			name: "http_403",
			rt: func(req *http.Request) (*http.Response, error) {
				return rawResponse(403, "forbidden "+canary, nil), nil
			},
			wantGap: "HTTP 403",
		},
		{
			name: "http_500",
			rt: func(req *http.Request) (*http.Response, error) {
				return rawResponse(500, "stack trace "+canary, nil), nil
			},
			wantGap: "HTTP 500",
		},
		{
			name: "http_302_redirect",
			rt: func(req *http.Request) (*http.Response, error) {
				return rawResponse(302, "moved "+canary, http.Header{"Location": []string{"https://evil.example/" + canary}}), nil
			},
			wantGap: "redirect",
		},
		{
			name: "oversized_response",
			rt: func(req *http.Request) (*http.Response, error) {
				return rawResponse(200, strings.Repeat("x", (2<<20)+100)+canary, nil), nil
			},
			wantGap: "2 MiB",
		},
		{
			name: "timeout",
			rt: func(req *http.Request) (*http.Response, error) {
				return nil, context.DeadlineExceeded
			},
			wantGap: "timed out",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report, err := Review(t.Context(), p.dir, Options{
				Base:    "HEAD",
				Callers: true,
				Routes:  true,
				Server: &ServerConfig{
					URL:        "https://tessera.internal",
					APIKey:     canary,
					HTTPClient: &http.Client{Transport: tc.rt},
				},
			})
			if err != nil {
				t.Fatalf("Review returned error on fail-open case: %v", err)
			}
			// GateError MUST remain nil (no breaking specs, not frozen).
			if gateErr := report.GateError(false); gateErr != nil {
				t.Fatalf("server failure broke GateError: %v", gateErr)
			}
			brief, err := report.Brief(BriefPage{Limit: 5}, false)
			if err != nil {
				t.Fatalf("Brief failed: %v", err)
			}
			// Status MUST NOT become "incomplete" due to server failure.
			if brief.Status == "incomplete" || brief.Gate != "pass" {
				t.Fatalf("server failure set incomplete/fail: status=%q gate=%q", brief.Status, brief.Gate)
			}
			if brief.Coverage.ServerConsumers == "" {
				t.Fatalf("expected ServerConsumers status populated, got %+v", brief.Coverage)
			}
			joined := strings.Join(brief.Unknowns, " | ")
			if !strings.Contains(joined, tc.wantGap) {
				t.Fatalf("expected gap containing %q in unknowns %v", tc.wantGap, brief.Unknowns)
			}
			rawBrief, _ := json.Marshal(brief)
			rawReport, _ := json.Marshal(report)
			md := brief.Markdown()
			if strings.Contains(string(rawBrief), canary) || strings.Contains(string(rawReport), canary) || strings.Contains(md, canary) {
				t.Fatalf("canary leaked in %s", tc.name)
			}
		})
	}
}

func TestServerBridgeEnrichesRemovedRouteImpactContextAndPreflight(t *testing.T) {
	p := newRangeFixture(t)
	const routeFile = "services/orders/routes.ts"
	p.write(routeFile, "app.get('/orders/:id', handler)\n")
	p.write("services/orders/openapi.yaml", serverBridgeOrdersSpec)
	base := p.save()
	p.write(routeFile, "app.get('/health', handler)\n")
	head := p.save()

	var lookups atomic.Int32
	var failFirst atomic.Bool
	failFirst.Store(true)

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if failFirst.Load() {
			return rawResponse(500, "transient failure", nil), nil
		}
		switch req.URL.Path {
		case "/api/v1/services":
			lookups.Add(1)
			return jsonResponse(200, map[string]any{
				"services": []domain.Service{{ID: "svc-orders", Name: "orders"}},
			}), nil
		case "/api/v1/dependencies":
			return jsonResponse(200, map[string]any{
				"dependencies": []domain.ServiceDependency{
					{
						ConsumerServiceName: "checkout",
						ProducerServiceName: "orders",
						OperationKey:        "GET /orders/{id}",
						Source:              domain.SourceOTLP,
						Status:              domain.DepActive,
						CallCount:           88,
					},
				},
			}), nil
		}
		return rawResponse(404, "", nil), nil
	})

	proj, err := NewProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	proj.WithServer(&ServerConfig{
		URL:        "https://tessera.internal",
		HTTPClient: &http.Client{Transport: rt},
	})
	if !proj.HasServer() {
		t.Fatal("expected HasServer() == true")
	}

	// First Review fails server lookup -> must NOT pin the failed report in pinnedReview!
	firstRaw, err := proj.Review(t.Context(), mcp.ReviewRequest{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	firstBrief := firstRaw.(Brief)
	if firstBrief.Coverage.ServerConsumers != "failed" {
		t.Fatalf("expected failed server status on first call: %+v", firstBrief.Coverage)
	}
	if proj.pinnedReview != nil {
		t.Fatal("failed server lookup must not be pinned in pinnedReview")
	}

	// Now server recovers -> second Review re-queries and enriches REGISTRATION_MISSING!
	failFirst.Store(false)
	secondRaw, err := proj.Review(t.Context(), mcp.ReviewRequest{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	secondBrief := secondRaw.(Brief)
	if secondBrief.Coverage.ServerConsumers != "ok" || len(secondBrief.Findings) == 0 {
		t.Fatalf("expected recovered server enrichment: %+v", secondBrief)
	}
	foundRouteConsumer := false
	for _, f := range secondBrief.Findings {
		if f.Rule == "REGISTRATION_MISSING" {
			for _, e := range f.Evidence {
				if e.Consumer == "checkout" && e.Provenance == ProvenanceServerObserved && e.ObservedCalls == 88 {
					foundRouteConsumer = true
				}
			}
		}
	}
	if !foundRouteConsumer {
		t.Fatalf("expected server consumer attached to REGISTRATION_MISSING: %+v", secondBrief.Findings)
	}

	// Impact on spec enriches matched hit with server consumers (without polluting local p.impact cache).
	impRaw, err := proj.Impact(t.Context(), "services/orders/openapi.yaml", 4, 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	imp := impRaw.(ImpactReport)
	if imp.ServerStatus == nil || imp.ServerStatus.Status != "ok" || len(imp.Results) == 0 || len(imp.Results[0].ServerConsumers) != 1 || imp.Results[0].ServerConsumers[0].Consumer != "checkout" {
		t.Fatalf("expected enriched impact hit: %+v", imp)
	}
	// Verify local cache does not hold server consumers.
	for _, cached := range proj.impact.hits {
		if len(cached.ServerConsumers) != 0 {
			t.Fatalf("p.impact cache must remain purely local: %+v", cached.ServerConsumers)
		}
	}

	// Context appends server consumer hit matching query "checkout".
	ctxRaw, err := proj.Context(t.Context(), "checkout", 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkoutCtx := ctxRaw.(CheckoutContext)
	if len(checkoutCtx.Results) == 0 || checkoutCtx.Results[0].Source != ProvenanceServerObserved || checkoutCtx.Results[0].Consumer != "checkout" {
		t.Fatalf("expected server consumer in context: %+v", checkoutCtx)
	}

	// Preflight automatically carries server enrichment for both impact and review.
	pfRaw, err := proj.Preflight(t.Context(), mcp.PreflightRequest{File: "services/orders/openapi.yaml", Line: 4})
	if err != nil {
		t.Fatal(err)
	}
	pf := pfRaw.(PreflightReport)
	if pf.Impact == nil || pf.Impact.ServerStatus == nil || pf.Impact.ServerStatus.Status != "ok" {
		t.Fatalf("expected enriched preflight impact: %+v", pf.Impact)
	}
	if pf.MatchedReview == nil || pf.MatchedReview.Coverage.ServerConsumers != "ok" {
		t.Fatalf("expected enriched preflight matched_review: %+v", pf.MatchedReview)
	}

	// The spec and its control share a producer. Fetch its live dependencies
	// once, and keep the observed order reader off the health check.
	start := lookups.Load()
	batch := runPreflight(t, proj, mcp.PreflightRequest{Locations: []mcp.SourceLocation{{File: "services/orders/openapi.yaml", Line: 4}, {File: routeFile, Line: 1}}})
	if n := lookups.Load() - start; n != 1 || batch.ServerStatus == nil || batch.ServerStatus.ProducersQueried != 1 || batch.ServerStatus.Status != "ok" {
		t.Fatalf("batch lookups=%d status=%+v", n, batch.ServerStatus)
	}
	for i, loc := range batch.Locations {
		if loc.Impact.ServerStatus != nil || len(loc.Impact.Results) != 1 || len(loc.Impact.Results[0].ServerConsumers) != 1-i {
			t.Fatalf("location %d consumers %+v", i, loc.Impact)
		}
	}

	// Suppress unused import warning on time if unused.
	_ = time.Second
}

func TestServerBridgeCapsUsedFieldsAndConsumersAndPagination(t *testing.T) {
	var pagesSeen int
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/v1/services":
			pagesSeen++
			if pagesSeen == 1 {
				// Full first page of unrelated services -> forces pagination to page 2.
				svcs := make([]domain.Service, serverServicePageSize)
				for i := range svcs {
					svcs[i] = domain.Service{ID: "other-" + string(rune('a'+(i%26))), Name: "orders-other"}
				}
				return jsonResponse(200, map[string]any{"services": svcs}), nil
			}
			// Page 2 finds exact OTelServiceName match.
			return jsonResponse(200, map[string]any{
				"services": []domain.Service{{ID: "svc-orders-2", Name: "orders-svc", OTelServiceName: "orders"}},
			}), nil
		case "/api/v1/dependencies":
			deps := make([]domain.ServiceDependency, 210)
			manyFields := make([]string, 80)
			for i := range manyFields {
				manyFields[i] = "field_" + string(rune('a'+(i%26))) + "_" + string(rune('0'+(i/26)))
			}
			for i := range deps {
				deps[i] = domain.ServiceDependency{
					ConsumerServiceName: "consumer-" + string(rune('a'+(i%26))) + "-" + string(rune('0'+(i/26))),
					ProducerServiceName: "orders",
					OperationKey:        "GET /orders/{id}",
					Source:              domain.SourceDeclared,
					Status:              domain.DepActive,
					UsedFields:          manyFields,
				}
			}
			return jsonResponse(200, map[string]any{"dependencies": deps}), nil
		}
		return rawResponse(404, "", nil), nil
	})

	byProd, status := lookupServerConsumers(t.Context(), &ServerConfig{
		URL:        "https://tessera.internal",
		HTTPClient: &http.Client{Transport: rt},
	}, []string{"orders"}, serverSelection{})
	if pagesSeen != 2 {
		t.Fatalf("expected 2 service pages queried, got %d", pagesSeen)
	}
	if status.Status != "partial" || len(byProd["orders"]) != maxServerConsumersPerService {
		t.Fatalf("expected capped 200 consumers with partial gap, got status=%+v len=%d", status, len(byProd["orders"]))
	}
	if len(byProd["orders"][0].UsedFields) != maxServerUsedFields {
		t.Fatalf("expected used_fields capped at %d, got %d", maxServerUsedFields, len(byProd["orders"][0].UsedFields))
	}
}

func TestServerBridgeScopesBeforeTruncationAndPinsHiddenRows(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/orders/openapi.yaml"
	p.write(file, serverBridgeOrdersSpec)
	p.save()
	const op = "GET /orders/{id}"
	deps := []domain.ServiceDependency{}
	for i := range 204 {
		deps = append(deps, domain.ServiceDependency{ConsumerServiceName: fmt.Sprintf("a-client-%03d", i), OperationKey: "GET /archive", Source: domain.SourceDeclared, Status: domain.DepActive})
	}
	for i := range 7 {
		deps = append(deps, domain.ServiceDependency{ConsumerServiceName: fmt.Sprintf("z-client-%d", i), ProducerServiceID: "orders-id", OperationKey: op, Source: domain.SourceDeclared, Status: domain.DepActive})
	}
	cfg := stubServerDependencies(t, &deps)
	proj, err := NewProject(t.Context(), p.dir, "HEAD", "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	proj.WithServer(cfg)
	req := mcp.PlanRequest{Operation: op, Service: "orders", Change: "remove_operation", Limit: 5}
	plan := func() ChangePlan {
		t.Helper()
		value, err := proj.Investigate(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return value.(ChangePlan)
	}
	first := plan()
	if first.NextOffset != 5 || first.Target == nil || first.Target.ServerDependencies != 7 || len(first.Target.ServerConsumers) != 5 || first.Target.ServerStatus.Status != "ok" {
		t.Fatalf("%+v", first)
	}
	req.Offset, req.ExpectedPlan = first.NextOffset, first.ID
	rest := plan()
	if rest.NextOffset != 0 || len(rest.Target.ServerConsumers) != 2 || rest.Target.ServerConsumers[1].Consumer != "z-client-6" {
		t.Fatalf("%+v", rest)
	}
	deps[len(deps)-1].UsedFields = []string{"currency"}
	if _, err := proj.Investigate(t.Context(), req); err == nil || !strings.Contains(err.Error(), "expected_plan mismatch") {
		t.Fatal(err)
	}
	value, err := proj.Context(t.Context(), "z-client", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(value)
	if bytes.Count(data, []byte("z-client-")) != 7 || bytes.Contains(data, []byte("a-client-")) {
		t.Fatal(string(data))
	}

	// A batched lookup covers both operations. One popular route cannot
	// consume every row before the other receives any evidence.
	selected := serverSelection{operations: map[reviewOperation]bool{{"orders", op}: true, {"orders", "GET /archive"}: true}}
	found, status := lookupServerConsumers(t.Context(), cfg, []string{"orders"}, selected)
	n := 0
	for _, row := range found["orders"] {
		if row.OperationKey == op {
			n++
		}
	}
	if n != 7 || status.Status != "partial" || len(found["orders"]) != 200 {
		t.Fatal(n, status)
	}
	p.write(file, strings.Replace(serverBridgeOrdersSpec, "                  currency: {type: string}\n", "", 1))
	review, err := Review(t.Context(), p.dir, Options{Base: "HEAD", Callers: true, Server: cfg})
	if err != nil || len(review.Files) != 1 || len(review.Files[0].ServerConsumers) != 7 || review.ServerScan.Status != "ok" {
		t.Fatal(review, err)
	}
}

func stubServerDependencies(t *testing.T, deps *[]domain.ServiceDependency) *ServerConfig {
	t.Helper()
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || strings.Contains(req.URL.String(), "z-client") || strings.Contains(req.URL.String(), "archive") || strings.Contains(req.URL.String(), "currency") {
			t.Fatalf("unexpected lookup %s", req.URL)
		}
		switch req.URL.Path {
		case "/api/v1/services":
			return jsonResponse(200, map[string]any{"services": []domain.Service{{ID: "orders-id", Name: "orders", Environment: "production"}, {ID: "test-id", Name: "orders", Environment: "test"}}}), nil
		case "/api/v1/dependencies":
			if req.URL.Query().Get("producer_service_id") != "orders-id" {
				t.Fatalf("wrong producer %s", req.URL)
			}
			return jsonResponse(200, map[string]any{"dependencies": *deps}), nil
		}
		return rawResponse(404, "not found", nil), nil
	})
	return &ServerConfig{URL: "https://tessera.internal", Environment: "production", HTTPClient: &http.Client{Transport: rt}}
}

func TestServerBridgeSeparateInterfacesAndWithholdTraceLabels(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/orders/openapi.yaml"
	p.write(file, serverBridgeOrdersSpec)
	p.save()
	const op = "GET /orders/{id}"
	deps := []domain.ServiceDependency{
		{ConsumerServiceName: "billing", InterfaceID: "public-id", InterfaceName: "public", OperationKey: op, Source: domain.SourceDeclared, Status: domain.DepActive, UsedFields: []string{"currency"}},
		{ConsumerServiceName: "billing", InterfaceID: "admin-id", InterfaceName: "admin", OperationKey: op, Source: domain.SourceDeclared, Status: domain.DepActive, UsedFields: []string{"id"}},
		{ConsumerServiceName: "analytics", OperationKey: "GET /users/private-marker", Source: domain.SourceOTLP, Status: domain.DepActive},
		{ConsumerServiceName: "reports", OperationKey: "GET /orders/private-marker", ContractOperationKey: op, Source: domain.SourceOTLP, Status: domain.DepActive},
		{ConsumerServiceName: "wrong", ProducerServiceID: "test-id", OperationKey: op, Source: domain.SourceDeclared, Status: domain.DepActive},
	}
	cfg := stubServerDependencies(t, &deps)
	proj, err := NewProject(t.Context(), p.dir, "HEAD", "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	proj.WithServer(cfg)
	for _, query := range []string{"billing", "analytics", "reports", "public-id", "wrong"} {
		value, err := proj.Context(t.Context(), query, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(value)
		n := map[string]int{"billing": 2, "public-id": 1}[query]
		if bytes.Count(data, []byte(`"interface_id"`)) != n || bytes.Contains(data, []byte("private-marker")) || bytes.Contains(data, []byte(`"consumer":"wrong"`)) {
			t.Fatalf("%s %s", query, data)
		}
	}
	p.write(file, strings.Replace(serverBridgeOrdersSpec, "                  currency: {type: string}\n", "", 1))
	r, err := Review(t.Context(), p.dir, Options{Base: "HEAD", Callers: true, Server: cfg})
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.Brief(BriefPage{Limit: 5}, false)
	if err != nil || len(b.Findings) != 1 {
		t.Fatal(err, b)
	}
	seen := map[string]string{}
	for _, row := range b.Findings[0].Evidence {
		if row.Consumer == "billing" {
			seen[row.InterfaceID] = row.FieldUsage
		}
	}
	if seen["public-id"] != "declared" || seen["admin-id"] != "unverified" {
		t.Fatal(seen)
	}
	md := b.Markdown()
	if !strings.Contains(md, "admin-id") || !strings.Contains(md, "public-id") || strings.Contains(md, "private-marker") {
		t.Fatal(md)
	}
	data, _ := json.Marshal(r)
	if bytes.Contains(data, []byte("private-marker")) || r.ServerScan.Status != "partial" {
		t.Fatal(string(data))
	}
}

func TestPinnedReviewRefreshesConsumerEvidence(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/orders/openapi.yaml"
	p.write(file, serverBridgeOrdersSpec)
	base := p.save()
	p.write(file, strings.Replace(serverBridgeOrdersSpec, "                  currency: {type: string}\n", "", 1))
	head := p.save()
	proj, err := NewProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	var reads int
	deps := []domain.ServiceDependency{}
	var unavailable bool
	cfg := stubServerDependencies(t, &deps)
	original := cfg.HTTPClient.Transport
	cfg.HTTPClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/v1/dependencies" {
			reads++
			if unavailable {
				return rawResponse(503, "private marker", nil), nil
			}
		}
		return original.RoundTrip(req)
	})
	proj.WithServer(cfg)
	review := func() Brief {
		t.Helper()
		r, err := proj.Review(t.Context(), mcp.ReviewRequest{Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		return r.(Brief)
	}
	initial := review()
	cached := proj.pinnedReview
	if cached == nil || len(initial.Findings) != 1 || reads != 1 {
		t.Fatal(initial, reads)
	}
	deps = []domain.ServiceDependency{{ConsumerServiceName: "billing", OperationKey: "GET /orders/{id}", Source: domain.SourceDeclared, Status: domain.DepActive, UsedFields: []string{"currency"}}}
	active := review()
	if active.ReviewID == initial.ReviewID || reads != 2 || len(active.Findings[0].Evidence) != 1 || active.Findings[0].Evidence[0].Consumer != "billing" {
		t.Fatal(active, reads)
	}
	if proj.pinnedReview != cached || cached.ServerScan != nil || len(cached.Files[0].ServerConsumers) != 0 {
		t.Fatal("server data entered the Git comparison cache")
	}
	if _, err := proj.Review(t.Context(), mcp.ReviewRequest{ExpectedReview: initial.ReviewID}); err == nil || !strings.Contains(err.Error(), "expected_review mismatch") {
		t.Fatal(err)
	}
	if _, err := proj.Repair(t.Context(), mcp.RepairRequest{ExpectedReview: initial.ReviewID}); err == nil || !strings.Contains(err.Error(), "expected_review mismatch") {
		t.Fatal(err)
	}

	// A single preflight compares the pinned diff and traces the head file.
	// Both uses must share the same GET, even on a refresh failure.
	before := reads
	pf := runPreflight(t, proj, mcp.PreflightRequest{File: file, Line: 4})
	if reads-before != 1 || pf.MatchedReview == nil || pf.MatchedReview.ReviewID != active.ReviewID || pf.Impact == nil || len(pf.Impact.Results[0].ServerConsumers) != 1 {
		t.Fatal(reads-before, pf)
	}
	unavailable = true
	before = reads
	failed := runPreflight(t, proj, mcp.PreflightRequest{File: file, Line: 4})
	raw, _ := json.Marshal(failed)
	if reads-before != 1 || failed.MatchedReview.Coverage.ServerConsumers != "failed" || failed.Impact.ServerStatus.Status != "failed" || bytes.Contains(raw, []byte("billing")) || bytes.Contains(raw, []byte("private marker")) {
		t.Fatalf("%d %s", reads-before, raw)
	}
	unavailable = false
	deps = nil
	if empty := review(); empty.Coverage.ServerConsumers != "failed" || empty.ReviewID == initial.ReviewID || len(empty.Findings[0].Evidence) != 0 {
		t.Fatal("missing list treated as no consumers", empty)
	}
	deps = []domain.ServiceDependency{}
	after := review()
	if after.ReviewID != initial.ReviewID || len(after.Findings[0].Evidence) != 0 || len(active.Findings[0].Evidence) != 1 {
		t.Fatal(after)
	}
}

func TestLocationReadsHaveABoundedLifetime(t *testing.T) {
	count := 0
	cfg := &ServerConfig{URL: "https://tessera.internal", HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		count++
		return jsonResponse(200, map[string]int{"n": count}), nil
	})}}
	newClient := func(config *ServerConfig) *serverBridgeClient {
		t.Helper()
		c, err := newServerBridgeClient(config)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	scope := cfg.forPreflight()
	c1, c2 := newClient(scope), newClient(scope)
	var data struct{ N int }
	for _, c := range []*serverBridgeClient{c1, c2} {
		if err := c.getJSON(t.Context(), "/first", &data); err != nil || data.N != 1 {
			t.Fatal(data, err)
		}
	}
	scope.reads.bytes = maxPreflightServerBytes
	for _, c := range []*serverBridgeClient{c1, c2} {
		if err := c.getJSON(t.Context(), "/next", &data); err == nil || !err.fatal || count != 2 {
			t.Fatal(err, count)
		}
		if err := c.getJSON(t.Context(), "/first", &data); err != nil || data.N != 1 {
			t.Fatal(data, err)
		}
	}
	if err := newClient(cfg.forPreflight()).getJSON(t.Context(), "/first", &data); err != nil || data.N != 3 {
		t.Fatal(data, err)
	}
}

func TestServerCounterProvenance(t *testing.T) {
	// Older servers may send a counter next to a declaration or call site.
	for source, want := range map[domain.DependencySource]int64{
		domain.SourceDeclared: 0, domain.SourceStatic: 0, domain.SourceOTLP: 97,
	} {
		row, ok := sanitizeServerDependency("orders", domain.ServiceDependency{
			ConsumerServiceName: "billing", OperationKey: "GET /orders", Status: domain.DepActive,
			Source: source, CallCount: 97,
		})
		if !ok || row.CallCount != want {
			t.Fatalf("%s returned %+v", source, row)
		}
	}
}
