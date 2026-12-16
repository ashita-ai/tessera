package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/localreview"
)

func setupWorkspaceConfigFixture(t *testing.T) (wsFile string, root string) {
	t.Helper()
	root = t.TempDir()
	write := func(rel, body string) {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}

	write("team-a/api/routes.ts", "app.get('/alpha', handler)\n")
	write("team-b/api/routes.ts", "app.get('/beta', handler)\n")
	write("specs/openapi.yaml", callerSpec)
	write("workspace/storefront/client.ts", "fetch('http://catalog/books/42')\n")
	write("workspace/"+discovery.WorkspaceFilename, `version: 1
name: Bookshop Workspace
inputs:
  - path: ./storefront
  - path: ../team-a/api
    name: team-a-api
  - path: ../team-b/api
    name: team-b-api
  - path: ../specs/openapi.yaml
    name: catalog
`)
	return filepath.Join(root, "workspace", discovery.WorkspaceFilename), root
}

func TestScanWorkspaceConfig(t *testing.T) {
	wsFile, _ := setupWorkspaceConfigFixture(t)

	out, err := runCLI(t, "scan", "--workspace", wsFile, "--format", "json")
	if err != nil {
		t.Fatalf("scan --workspace failed: %v", err)
	}
	var resp domain.ScanResponse
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out)
	}
	if resp.Path != "Bookshop Workspace" {
		t.Fatalf("expected workspace name, got %q", resp.Path)
	}
	foundCatalogSpec := false
	for _, sp := range resp.Specs {
		if sp.ServiceName == "catalog" && sp.RelPath == "catalog/openapi.yaml" {
			foundCatalogSpec = true
		}
	}
	if !foundCatalogSpec {
		t.Fatalf("missing aliased catalog spec in %+v", resp.Specs)
	}
	seenServices := map[string]bool{}
	for _, s := range resp.Services {
		seenServices[s.Name] = true
	}
	for _, want := range []string{"catalog", "storefront", "team-a-api", "team-b-api"} {
		if !seenServices[want] {
			t.Fatalf("missing service %q in %+v", want, resp.Services)
		}
	}
	foundCall := false
	for _, d := range resp.Dependencies {
		if d.Consumer == "storefront" && d.Producer == "catalog" && d.OperationKey == "GET /books/{id}" {
			foundCall = true
		}
	}
	if !foundCall {
		t.Fatalf("expected cross-repo call storefront -> catalog, got %+v", resp.Dependencies)
	}

	// Table format also works.
	tableOut, err := runCLI(t, "scan", "--workspace", wsFile)
	if err != nil || !strings.Contains(tableOut, "Bookshop Workspace") {
		t.Fatalf("scan table failed: %v\n%s", err, tableOut)
	}

	// Flag conflicts on scan.
	if _, err := runCLI(t, "scan", "--workspace", wsFile, "."); err == nil {
		t.Fatal("scan accepted --workspace with positional arg")
	}
	if _, err := runCLI(t, "scan", "--workspace", wsFile, "--import"); err == nil {
		t.Fatal("scan accepted --workspace with --import")
	}
}

func TestExploreWorkspaceConfigFlagValidation(t *testing.T) {
	wsFile, _ := setupWorkspaceConfigFixture(t)

	cases := [][]string{
		{"explore", "--workspace", wsFile, "."},
		{"explore", "--workspace", wsFile, "--k8s", "-"},
		{"explore", "--workspace", wsFile, "--namespace", "shop"},
		{"explore", "--workspace", wsFile, "--base", "HEAD"},
		{"explore", "--workspace", wsFile, "--head", "HEAD"},
		{"explore", "--workspace", filepath.Join(filepath.Dir(wsFile), "missing.yaml")},
	}
	for _, args := range cases {
		if _, err := runCLI(t, args...); err == nil {
			t.Errorf("explore unexpectedly accepted %v", args)
		}
	}
}

func TestMCPWorkspaceConfigAndPrintConfig(t *testing.T) {
	wsFile, _ := setupWorkspaceConfigFixture(t)
	absWS, err := filepath.Abs(wsFile)
	if err != nil {
		t.Fatal(err)
	}

	// --print-config emits --workspace <absPath>.
	args := printedArgs(t, "--workspace", wsFile)
	if len(args) != 3 || args[0] != "mcp" || args[1] != "--workspace" || args[2] != absWS {
		t.Fatalf("unexpected printed args: %q", args)
	}

	// --print-config with --server and --environment emits both, omits --api-key, prints stderr reminder.
	t.Setenv("TESSERA_API_KEY", "tsr_ENV_CANARY_SECRET")
	stdout, stderr, err := execCLIWithStreams(t, "mcp", "--workspace", wsFile, "--server", "https://tessera.internal/", "--environment", "production", "--print-config")
	if err != nil {
		t.Fatalf("mcp --workspace --server --print-config failed: %v", err)
	}
	if strings.Contains(stdout, "tsr_ENV_CANARY_SECRET") || strings.Contains(stdout, "--api-key") || strings.Contains(stderr, "tsr_ENV_CANARY_SECRET") {
		t.Fatalf("secret leaked in print-config output: stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(stderr, "TESSERA_API_KEY") {
		t.Fatalf("expected stderr reminder about TESSERA_API_KEY, got %q", stderr)
	}
	if !strings.Contains(stdout, `"--server"`) || !strings.Contains(stdout, `"https://tessera.internal"`) || !strings.Contains(stdout, `"--environment"`) || !strings.Contains(stdout, `"production"`) {
		t.Fatalf("missing server/environment in printed config: %s", stdout)
	}

	// Mutual exclusion and invalid flag combinations.
	for _, bad := range [][]string{
		{"mcp", "--workspace", wsFile, "--local", "."},
		{"mcp", "--workspace", wsFile, "--db", "sqlite://:memory:"},
		{"mcp", "--workspace", wsFile, "--base", "HEAD", "--print-config"},
		{"mcp", "--workspace", wsFile, "--head", "HEAD", "--print-config"},
		{"mcp", "--workspace", wsFile, "--server", "https://tessera.internal", "--api-key", "secret", "--print-config"},
	} {
		if out, err := runCLI(t, bad...); err == nil || out != "" {
			t.Errorf("mcp accepted conflicting flags %v: out=%q err=%v", bad, out, err)
		}
	}

	// End-to-end stdio MCP session with --workspace.
	cmd := NewRootCmd()
	var in, out bytes.Buffer
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":0,"method":"tools/list"}`)
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_context","arguments":{"query":"GET /books"}}}`)
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tessera_impact","arguments":{"file":"storefront/client.ts","line":1}}}`)
	fmt.Fprintln(&in, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"file":"storefront/client.ts","line":1}}}`)
	cmd.SetArgs([]string{"mcp", "--workspace", wsFile})
	cmd.SetIn(&in)
	cmd.SetOut(&out)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("mcp --workspace session failed: %v", err)
	}
	dec := json.NewDecoder(&out)
	var replies [4]localReply
	for i := range replies {
		if err := dec.Decode(&replies[i]); err != nil {
			t.Fatalf("decode reply %d: %v", i, err)
		}
		if replies[i].Result.Failed {
			t.Fatalf("call %d failed: %+v", i, replies[i])
		}
	}
	var ctxRes localreview.CheckoutContext
	if err := json.Unmarshal(replies[1].Result.Structured, &ctxRes); err != nil || ctxRes.Scope != "workspace" || len(ctxRes.Results) == 0 {
		t.Fatalf("unexpected context result: %s", replies[1].Result.Structured)
	}
	var impRes localreview.ImpactReport
	if err := json.Unmarshal(replies[2].Result.Structured, &impRes); err != nil || impRes.Status != "located" || len(impRes.Results) == 0 || impRes.Results[0].Service != "catalog" {
		t.Fatalf("unexpected impact result: %s", replies[2].Result.Structured)
	}
	var pfRes localreview.PreflightReport
	if err := json.Unmarshal(replies[3].Result.Structured, &pfRes); err != nil || pfRes.Mode != "impact" || pfRes.Status != "located" {
		t.Fatalf("unexpected preflight result: %s", replies[3].Result.Structured)
	}
}
