package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func printedArgs(t *testing.T, flags ...string) []string {
	t.Helper()
	out, err := runCLI(t, append([]string{"mcp", "--print-config"}, flags...)...)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	d := json.NewDecoder(strings.NewReader(out))
	d.DisallowUnknownFields()
	if !json.Valid([]byte(out)) || d.Decode(&config) != nil || len(config.Servers) != 1 {
		t.Fatalf("invalid config: %q", out)
	}
	server := config.Servers["tessera"]
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(server.Command) || server.Command != exe || len(server.Args) < 3 || server.Args[0] != "mcp" {
		t.Fatalf("server: %+v", server)
	}
	return server.Args
}

func TestPrintMCPConfigPinsOnlyExplicitRevisions(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	base := p.save()
	p.write("services/catalog/openapi.yaml", strings.Replace(callerSpec, "    delete: {}\n", "", 1))
	head := p.save()
	t.Chdir(p.dir)
	actual, err := filepath.EvalSymlinks(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	local := []string{"mcp", "--local", actual}
	t.Setenv("TESSERA_DATABASE_URL", "sqlite://./unexpected.db")
	if args := printedArgs(t, "--local", "."); !reflect.DeepEqual(args, local) {
		t.Fatalf("default must follow HEAD: %q", args)
	}
	if args := printedArgs(t, "--local", ".", "--base", "HEAD^"); !reflect.DeepEqual(args, append(local, "--base", base)) {
		t.Fatalf("base: %q", args)
	}
	args := printedArgs(t, "--local", ".", "--head", "HEAD")
	if !reflect.DeepEqual(args, append(local, "--base", base, "--head", head)) {
		t.Fatalf("pinned: %q", args)
	}
	if status := p.git("status", "--porcelain"); status != "" {
		t.Fatalf("created a file: %s", status)
	}
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.save()
	t.Chdir(t.TempDir())
	cmd := NewRootCmd()
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_review"}}` + "\n"))
	var out strings.Builder
	cmd.SetOut(&out)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var response localReply
	var result localreview.Brief
	if json.Unmarshal([]byte(out.String()), &response) != nil || json.Unmarshal(response.Result.Structured, &result) != nil || result.Base != base || result.Head != head || result.Status != "breaking" {
		t.Fatalf("wrong session: %s", out.String())
	}
}

func TestPrintMCPConfigValidatesWorkspace(t *testing.T) {
	p := rangeFixture{t, t.TempDir()}
	p.write("client/src.ts", "fetch('/books/42')")
	p.write("catalog.yaml", callerSpec)
	t.Chdir(p.dir)
	args := printedArgs(t, "--local", "client", "--local", "catalog.yaml")
	if len(args) != 5 || args[1] != "--local" || args[3] != "--local" {
		t.Fatal(args)
	}
	for i, name := range []string{"client", "catalog.yaml"} {
		path := args[2*i+2]
		if !filepath.IsAbs(path) || filepath.Base(path) != name {
			t.Fatalf("invalid workspace: %q", args)
		}
	}
	for _, flags := range [][]string{nil, {"--db", "sqlite://./unexpected.db"}, {"--local", "client", "--db", "sqlite://./unexpected.db"}, {"--local", "client", "--head", "HEAD"}, {"--local", "catalog.yaml", "--base", "HEAD"}, {"--local", "missing"}, {"--local", "https://example.org/project.git"}, {"--local", "client", "--local", "client"}} {
		out, err := runCLI(t, append([]string{"mcp", "--print-config"}, flags...)...)
		if err == nil || out != "" {
			t.Errorf("accepted %v: %q %v", flags, out, err)
		}
	}
	entries, err := os.ReadDir(p.dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("unexpected output: %v %v", entries, err)
	}
}

func TestPrintMCPConfigPreservesArgumentBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a folder with spaces, $x & stuff")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(path)
	got := printedArgs(t, "--local", ".")
	if len(got) != 3 || filepath.Base(got[2]) != filepath.Base(path) {
		t.Fatalf("split an argument: %q", got)
	}
}
