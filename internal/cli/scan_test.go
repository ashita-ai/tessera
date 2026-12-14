package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func workspaceFixture(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if err := os.WriteFile("specs/unselected.yaml", []byte("openapi: 3.0.3\ninfo: {title: Unselected, version: '1'}\npaths: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return []string{"storefront", "specs/catalog.yaml"}
}

func checkWorkspace(t *testing.T, data []byte) domain.ScanResponse {
	t.Helper()
	var scan domain.ScanResponse
	if err := json.Unmarshal(data, &scan); err != nil {
		t.Fatal(err)
	}
	if scan.Path != workspaceName || len(scan.Services) != 2 || len(scan.Dependencies) != 1 || len(scan.Specs) != 1 ||
		bytes.Contains(data, []byte("unselected")) || bytes.Contains(data, []byte("specs/catalog.yaml")) {
		t.Fatalf("unexpected workspace: %s", data)
	}
	edge := scan.Dependencies[0]
	if edge.Consumer != "storefront" || edge.Producer != "catalog" || edge.OperationKey != "GET /books" || edge.Evidence != "storefront/client.ts:2" {
		t.Fatalf("missing cross-project call: %+v", edge)
	}
	return scan
}

func TestLocalWorkspace(t *testing.T) {
	args := workspaceFixture(t)
	out, err := runCLI(t, append([]string{"scan", "-f", "json"}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	if scan := checkWorkspace(t, []byte(out)); scan.Imported {
		t.Fatal("local scan imported a workspace")
	}
	out, err = runCLI(t, "scan", args[1])
	if err != nil || !strings.Contains(out, "catalog") || !strings.Contains(out, "same paths") {
		t.Fatalf("standalone file: %s %v", out, err)
	}
	for _, invalid := range [][]string{
		{"scan", "--import", args[0], args[1]},
		{"scan", args[0], "https://example.invalid/api.git"},
		{"explore", "https://example.invalid/app.git", args[1]},
		{"explore", "--base", "HEAD", args[0], args[1]},
		{"explore", "--base", "HEAD", args[1]},
		{"explore", "--k8s", "-", args[0], args[1]},
	} {
		if _, err := runCLI(t, invalid...); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}

func TestScanRelativeSibling(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, dir := range []string{"repo", "tools"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile("repo/openapi.yaml", []byte("openapi: 3.0.3\ninfo: {title: Books, version: '1'}\npaths: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir("tools")
	out, err := runCLI(t, "scan", "../repo", "--format", "json")
	if err != nil {
		t.Fatal(err)
	}
	var scan domain.ScanResponse
	if err := json.Unmarshal([]byte(out), &scan); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(scan.Path) != "repo" || len(scan.Specs) != 1 {
		t.Fatalf("wrong sibling: %+v", scan)
	}
	for _, s := range []string{"", "-c", "git@example.com:org/repo.git", "https://example.com/../repo", "file:///tmp/../project", "a\n/../b"} {
		if got := localScanTarget(s); got != s {
			t.Errorf("%q was rewritten to %q", s, got)
		}
	}
}

func TestScanEvidenceSummary(t *testing.T) {
	var out strings.Builder
	scan := domain.ScanResponse{ClientSnapshots: []domain.ClientSnapshot{{Consumer: "app", Producer: "catalog", RelPath: "sdk/catalog.json", ProducerPath: "server/catalog.yml", MissingOperations: []string{"GET /new"}}}}
	for range 7 {
		scan.RouteMatches = append(scan.RouteMatches, domain.RouteMatch{Route: "GET /v2/items", Location: "catalog.py:42", SpecPath: "catalog.yml", Operation: "GET /items"})
		scan.Dependencies = append(scan.Dependencies, domain.InferredDepInfo{Consumer: "app", Producer: "catalog", OperationKey: "GET /items", Evidence: "api.ts:7"})
		scan.ImplementationFindings = append(scan.ImplementationFindings, domain.ImplementationFinding{Code: "UNDOCUMENTED_ROUTE", Location: "router.go:12"})
	}
	scan.ImplementationFindings = append(scan.ImplementationFindings, domain.ImplementationFinding{Code: "INVALID_OPENAPI", Message: "duplicate definition"})
	printScanEvidence(&out, &scan)
	for _, want := range []string{"7 source routes matched to OpenAPI", "catalog.py:42", "7 operation-specific", "api.ts:7", "sdk/catalog.json", "Missing GET /new", "router.go:12", "duplicate definition", "--format json"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
	if strings.Count(out.String(), "api.ts:7") != 6 || strings.Count(out.String(), "catalog.py:42") != 6 {
		t.Fatal("unbounded output")
	}
}
