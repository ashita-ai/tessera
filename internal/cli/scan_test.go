package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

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
