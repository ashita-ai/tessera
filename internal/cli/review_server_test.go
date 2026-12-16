package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestReviewAndMCPServerFlagValidationAndRedaction(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.save()

	const canary = "tsr_SECRET_CLI_CANARY_42"
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"review env without server", []string{"review", p.dir, "--environment", "prod"}, "--environment requires --server"},
		{"review key without server", []string{"review", p.dir, "--api-key", canary}, "--api-key requires --server"},
		{"review invalid url with creds", []string{"review", p.dir, "--server", "https://user:" + canary + "@tessera.internal"}, "credentials"},
		{"review empty server", []string{"review", p.dir, "--server", ""}, "--server requires"},
		{"mcp env without server", []string{"mcp", "--local", p.dir, "--environment", "prod", "--print-config"}, "--environment requires --server"},
		{"mcp key with print-config", []string{"mcp", "--local", p.dir, "--server", "https://tessera.internal", "--api-key", canary, "--print-config"}, "do not pass --api-key with --print-config"},
		{"mcp server without local", []string{"mcp", "--server", "https://tessera.internal"}, "--server requires --local or --workspace"},
		{"mcp server with db", []string{"mcp", "--db", "sqlite://:memory:", "--server", "https://tessera.internal"}, "none of the others can be"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := execCLIWithStreams(t, tc.args...)
			if err == nil {
				t.Fatalf("expected error for %v, got stdout=%q", tc.args, stdout)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%q, want substring %q", err.Error(), tc.want)
			}
			if strings.Contains(stdout, canary) || strings.Contains(stderr, canary) || strings.Contains(err.Error(), canary) {
				t.Fatalf("canary leaked! stdout=%q stderr=%q err=%v", stdout, stderr, err)
			}
		})
	}

	// Print-config with --local and --server emits --server/--environment, omits TESSERA_API_KEY, and reminds on stderr.
	t.Setenv("TESSERA_API_KEY", canary)
	stdout, stderr, err := execCLIWithStreams(t, "mcp", "--local", p.dir, "--server", "https://tessera.internal/", "--environment", "staging", "--print-config")
	if err != nil {
		t.Fatalf("mcp --local --server --print-config failed: %v", err)
	}
	if strings.Contains(stdout, canary) || strings.Contains(stderr, canary) || strings.Contains(stdout, "--api-key") {
		t.Fatalf("secret leaked in mcp print-config: stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(stdout, `"--server"`) || !strings.Contains(stdout, `"https://tessera.internal"`) || !strings.Contains(stdout, `"--environment"`) || !strings.Contains(stdout, `"staging"`) {
		t.Fatalf("missing server flags in printed config: %s", stdout)
	}
	if !strings.Contains(stderr, "TESSERA_API_KEY") {
		t.Fatalf("expected stderr reminder, got %q", stderr)
	}
}

func TestReviewAndMCPServerEndToEnd(t *testing.T) {
	const canary = "tsr_E2E_CANARY_KEY_777"
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		gotKey = r.Header.Get("X-API-Key")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/services":
			if r.URL.Query().Get("q") == "catalog" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"services": []domain.Service{{ID: "svc-cat", Name: "catalog", Environment: "production"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"services": []domain.Service{}})
		case "/api/v1/dependencies":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dependencies": []domain.ServiceDependency{
					{
						ConsumerServiceName: "checkout-svc",
						ProducerServiceName: "catalog",
						OperationKey:        "DELETE /books/{id}",
						Source:              domain.SourceDeclared,
						Status:              domain.DepActive,
					},
					{
						ConsumerServiceName:  "mobile-bff",
						ProducerServiceName:  "catalog",
						OperationKey:         "DELETE /books/99",
						ContractOperationKey: "DELETE /books/{id}",
						Source:               domain.SourceOTLP,
						Status:               domain.DepActive,
						CallCount:            312,
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := newRangeFixture(t)
	const spec = "services/catalog/openapi.yaml"
	p.write(spec, callerSpec)
	p.save()
	p.write(spec, strings.Replace(callerSpec, "    delete: {}\n", "", 1))

	t.Setenv("TESSERA_API_KEY", canary)

	// 1. tessera review --server -f brief
	briefOut, stderr, err := execCLIWithStreams(t, "review", p.dir, "--server", srv.URL, "--environment", "production", "-f", "brief")
	if !errors.Is(err, ErrBreaking) {
		t.Fatalf("expected ErrBreaking, got %v (stderr=%q)", err, stderr)
	}
	if gotKey != canary {
		t.Fatalf("expected X-API-Key %q, got %q", canary, gotKey)
	}
	if strings.Contains(briefOut, canary) || strings.Contains(stderr, canary) {
		t.Fatal("API key leaked into review brief output")
	}
	var brief localreview.Brief
	if err := json.Unmarshal([]byte(briefOut), &brief); err != nil {
		t.Fatalf("invalid brief JSON: %v\n%s", err, briefOut)
	}
	if brief.Coverage.ServerConsumers != "ok" || len(brief.Findings) != 1 || len(brief.Findings[0].Evidence) != 2 {
		t.Fatalf("unexpected enriched brief: %+v", brief)
	}

	// 2. tessera review --server (table format) separates provenance groups clearly.
	tableOut, _, err := execCLIWithStreams(t, "review", p.dir, "--server", srv.URL, "--environment", "production")
	if !errors.Is(err, ErrBreaking) {
		t.Fatalf("expected ErrBreaking in table format, got %v", err)
	}
	for _, want := range []string{
		"Server consumer check (environment production): ok",
		"Server-declared consumers (1)",
		"checkout-svc -> catalog",
		"Server-observed consumers (OTLP) (1)",
		"mobile-bff -> catalog",
		"calls=312",
	} {
		if !strings.Contains(tableOut, want) {
			t.Errorf("table output missing %q:\n%s", want, tableOut)
		}
	}

	// 3. tessera mcp --local <dir> --server <url>: verify initialize instructions and tessera_preflight!
	cmd := NewRootCmd()
	var in, out bytes.Buffer
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_preflight"}}`)
	cmd.SetArgs([]string{"mcp", "--local", p.dir, "--server", srv.URL, "--environment", "production"})
	cmd.SetIn(&in)
	cmd.SetOut(&out)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("mcp --local --server failed: %v", err)
	}
	if strings.Contains(out.String(), canary) {
		t.Fatal("API key leaked in MCP output")
	}
	dec := json.NewDecoder(&out)
	var initResp struct {
		Result struct {
			Instructions string `json:"instructions"`
		} `json:"result"`
	}
	if err := dec.Decode(&initResp); err != nil {
		t.Fatalf("decode initialize: %v", err)
	}
	if !strings.Contains(initResp.Result.Instructions, "Cross-repo consumer dependencies") {
		t.Fatalf("expected server enrichment sentence in MCP instructions: %q", initResp.Result.Instructions)
	}
	var pfReply localReply
	if err := dec.Decode(&pfReply); err != nil || pfReply.Result.Failed {
		t.Fatalf("decode preflight: %+v %v", pfReply, err)
	}
	var pf localreview.PreflightReport
	if err := json.Unmarshal(pfReply.Result.Structured, &pf); err != nil || pf.Review == nil || pf.Review.Coverage.ServerConsumers != "ok" {
		t.Fatalf("unexpected preflight report: %s", pfReply.Result.Structured)
	}

	// 4. Fail-open when server returns 500 on a non-breaking removed route.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal secret "+canary, http.StatusInternalServerError)
	}))
	defer errSrv.Close()

	pRoute := newRangeFixture(t)
	pRoute.write("services/catalog/routes.ts", "app.get('/books/:id', handler)\n")
	pRoute.save()
	pRoute.write("services/catalog/routes.ts", "app.get('/health', handler)\n")

	failOpenOut, _, err := execCLIWithStreams(t, "review", pRoute.dir, "--server", errSrv.URL, "-f", "brief")
	if err != nil {
		t.Fatalf("expected fail-open nil error on server 500, got %v", err)
	}
	if strings.Contains(failOpenOut, canary) {
		t.Fatal("canary leaked on fail-open")
	}
	var foBrief localreview.Brief
	if err := json.Unmarshal([]byte(failOpenOut), &foBrief); err != nil || foBrief.Gate != "pass" || foBrief.Status == "incomplete" || foBrief.Coverage.ServerConsumers != "failed" {
		t.Fatalf("unexpected fail-open brief: %+v", foBrief)
	}
}
