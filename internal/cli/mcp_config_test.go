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
	if err != nil || !filepath.IsAbs(server.Command) || server.Command != exe || len(server.Args) < 2 || server.Args[0] != "mcp" {
		t.Fatalf("server: %+v", server)
	}
	return server.Args
}

func TestMCPGitRootResolvesAtLaunch(t *testing.T) {
	t.Chdir(t.TempDir())
	args := printedArgs(t, "--git-root")
	if !reflect.DeepEqual(args, []string{"mcp", "--git-root"}) {
		t.Fatalf("configuration pinned a checkout: %q", args)
	}
	if out, err := runCLI(t, args...); err == nil || out != "" || !strings.Contains(err.Error(), "working tree") {
		t.Fatalf("outside Git: %q %v", out, err)
	}
	for _, name := range []string{"first", "second"} {
		p := newRangeFixture(t)
		p.write("nested dir/client.ts", name)
		p.write("api.yaml", callerSpec)
		head := p.save()
		t.Chdir(filepath.Join(p.dir, "nested dir"))
		p.write("api.yaml", strings.Replace(callerSpec, "    delete: {}\n", "", 1))
		var out strings.Builder
		cmd := NewRootCmd()
		cmd.SetArgs(args)
		cmd.SetIn(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"expected_base":"` + head + `"}}}` + "\n"))
		cmd.SetOut(&out)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		var reply localReply
		if err := json.Unmarshal([]byte(out.String()), &reply); err != nil || reply.Result.Failed ||
			!strings.Contains(string(reply.Result.Structured), head) || !strings.Contains(string(reply.Result.Structured), "api.yaml") {
			t.Fatalf("wrong worktree or missed sibling file: %s (%v)", out.String(), err)
		}
	}
}

func TestMCPGitRootRejectsConflictingScope(t *testing.T) {
	p := newRangeFixture(t)
	t.Chdir(p.dir)
	for _, arg := range []string{"--db=x", "--local=.", "--workspace=x", "--base=HEAD", "--head=HEAD", "--docker=x"} {
		if out, err := runCLI(t, "mcp", "--git-root", "--print-config", arg); err == nil || out != "" {
			t.Errorf("accepted %q: %s", arg, out)
		}
	}
	t.Setenv("GIT_DIR", filepath.Join(p.dir, ".git"))
	if _, err := currentGitRoot(t.Context()); err == nil {
		t.Fatal("accepted repository override")
	}
}

func TestMCPGitRootLinkedCheckout(t *testing.T) {
	p := newRangeFixture(t)
	p.write("src/client.ts", "fetch('/books')")
	p.save()
	linked := filepath.Join(t.TempDir(), "linked checkout")
	p.git("worktree", "add", "--detach", linked, "HEAD")
	t.Chdir(filepath.Join(linked, "src"))
	want, err := filepath.EvalSymlinks(linked)
	if err != nil {
		t.Fatal(err)
	}
	if root, err := currentGitRoot(t.Context()); err != nil || root != want {
		t.Fatalf("linked checkout root: %q %v", root, err)
	}
	t.Setenv("HOME", linked)
	t.Setenv("USERPROFILE", linked)
	if _, err := currentGitRoot(t.Context()); err == nil {
		t.Fatal("accepted a home directory as the automatic scope")
	}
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

func decodeDockerMCPConfig(t *testing.T, out string) []string {
	t.Helper()
	var config struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	d := json.NewDecoder(strings.NewReader(out))
	d.DisallowUnknownFields()
	if !json.Valid([]byte(out)) || d.Decode(&config) != nil || len(config.Servers) != 1 {
		t.Fatalf("invalid config JSON: %q", out)
	}
	server := config.Servers["tessera"]
	if server.Command != "docker" {
		t.Fatalf("expected command docker, got %q (%+v)", server.Command, server)
	}
	return server.Args
}

func TestPrintMCPConfigDockerSingleLocal(t *testing.T) {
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

	out, stderr, err := execCLIWithStreams(t, "mcp", "--local", ".", "--print-config", "--docker", "tessera:local")
	if err != nil {
		t.Fatalf("docker print-config failed: %v", err)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr: %q", stderr)
	}
	wantDefault := []string{
		"run", "--rm", "-i",
		"-v", actual + ":/workspace:ro",
		"tessera:local",
		"mcp", "--local", "/workspace",
	}
	if got := decodeDockerMCPConfig(t, out); !reflect.DeepEqual(got, wantDefault) {
		t.Fatalf("default docker args:\ngot:  %q\nwant: %q", got, wantDefault)
	}

	// Pin explicit --base and --head, plus --server and --environment without leaking TESSERA_API_KEY.
	t.Setenv("TESSERA_API_KEY", "tsr_DOCKER_CANARY_SECRET")
	out, stderr, err = execCLIWithStreams(t,
		"mcp", "--local", ".",
		"--base", "HEAD^", "--head", "HEAD",
		"--server", "https://tessera.internal/",
		"--environment", "production",
		"--print-config", "--docker", "ghcr.io/ashita-ai/tessera:v2.0.0",
	)
	if err != nil {
		t.Fatalf("docker pinned print-config failed: %v", err)
	}
	if strings.Contains(out, "tsr_DOCKER_CANARY_SECRET") || strings.Contains(out, "--api-key") || strings.Contains(stderr, "tsr_DOCKER_CANARY_SECRET") {
		t.Fatalf("secret leaked: stdout=%q stderr=%q", out, stderr)
	}
	if !strings.Contains(stderr, "TESSERA_API_KEY") {
		t.Fatalf("expected TESSERA_API_KEY note on stderr, got %q", stderr)
	}
	if strings.Contains(stderr, "host.docker.internal") {
		t.Fatalf("unexpected loopback hint for remote server: %q", stderr)
	}
	wantPinned := []string{
		"run", "--rm", "-i",
		"-v", actual + ":/workspace:ro",
		"ghcr.io/ashita-ai/tessera:v2.0.0",
		"mcp", "--local", "/workspace",
		"--base", base, "--head", head,
		"--server", "https://tessera.internal",
		"--environment", "production",
	}
	if got := decodeDockerMCPConfig(t, out); !reflect.DeepEqual(got, wantPinned) {
		t.Fatalf("pinned docker args:\ngot:  %q\nwant: %q", got, wantPinned)
	}
}

func TestPrintMCPConfigDockerMultiLocalAndSingleFile(t *testing.T) {
	p := rangeFixture{t, t.TempDir()}
	p.write("client/src.ts", "fetch('/books/42')\n")
	p.write("specs/catalog.yaml", callerSpec)
	t.Chdir(p.dir)
	absClient, err := filepath.Abs("client")
	if err != nil {
		t.Fatal(err)
	}
	absCatalog, err := filepath.Abs(filepath.Join("specs", "catalog.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	// Multiple --local paths preserve basenames at /workspace/<idx>/<basename>.
	out, stderr, err := execCLIWithStreams(t,
		"mcp", "--local", "client", "--local", filepath.Join("specs", "catalog.yaml"),
		"--print-config", "--docker", "tessera:local",
	)
	if err != nil {
		t.Fatalf("docker multi-local failed: %v (stderr=%q)", err, stderr)
	}
	wantMulti := []string{
		"run", "--rm", "-i",
		"-v", absClient + ":/workspace/0/client:ro",
		"-v", absCatalog + ":/workspace/1/catalog.yaml:ro",
		"tessera:local",
		"mcp", "--local", "/workspace/0/client", "--local", "/workspace/1/catalog.yaml",
	}
	if got := decodeDockerMCPConfig(t, out); !reflect.DeepEqual(got, wantMulti) {
		t.Fatalf("multi-local docker args:\ngot:  %q\nwant: %q", got, wantMulti)
	}

	// Single standalone API file preserves filename extension and stem.
	out, stderr, err = execCLIWithStreams(t,
		"mcp", "--local", filepath.Join("specs", "catalog.yaml"),
		"--print-config", "--docker", "tessera:local",
	)
	if err != nil {
		t.Fatalf("docker single file failed: %v (stderr=%q)", err, stderr)
	}
	wantFile := []string{
		"run", "--rm", "-i",
		"-v", absCatalog + ":/workspace/0/catalog.yaml:ro",
		"tessera:local",
		"mcp", "--local", "/workspace/0/catalog.yaml",
	}
	if got := decodeDockerMCPConfig(t, out); !reflect.DeepEqual(got, wantFile) {
		t.Fatalf("single file docker args:\ngot:  %q\nwant: %q", got, wantFile)
	}
}

func TestPrintMCPConfigDockerWorkspace(t *testing.T) {
	root := t.TempDir()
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
	write("specs/catalog.yaml", callerSpec)
	write("specs/openapi.yaml", callerSpec)
	write("workspace/storefront/client.ts", "fetch('http://catalog/books/42')\n")

	wsOK := filepath.Join(root, "workspace", "tessera-workspace.yaml")
	write("workspace/tessera-workspace.yaml", `version: 1
name: Bookshop
inputs:
  - path: ./storefront
  - path: ../team-a/api
    name: team-a-api
  - path: ../team-b/api
    name: team-b-api
  - path: ../specs/catalog.yaml
    name: catalog
`)
	out, stderr, err := execCLIWithStreams(t, "mcp", "--workspace", wsOK, "--print-config", "--docker", "tessera:local")
	if err != nil {
		t.Fatalf("docker workspace failed: %v (stderr=%q)", err, stderr)
	}
	wantWS := []string{
		"run", "--rm", "-i",
		"-v", filepath.Join(root, "workspace", "storefront") + ":/workspace/0/storefront:ro",
		"-v", filepath.Join(root, "team-a", "api") + ":/workspace/1/team-a-api:ro",
		"-v", filepath.Join(root, "team-b", "api") + ":/workspace/2/team-b-api:ro",
		"-v", filepath.Join(root, "specs", "catalog.yaml") + ":/workspace/3/catalog.yaml:ro",
		"tessera:local",
		"mcp",
		"--local", "/workspace/0/storefront",
		"--local", "/workspace/1/team-a-api",
		"--local", "/workspace/2/team-b-api",
		"--local", "/workspace/3/catalog.yaml",
	}
	if got := decodeDockerMCPConfig(t, out); !reflect.DeepEqual(got, wantWS) {
		t.Fatalf("workspace docker args:\ngot:  %q\nwant: %q", got, wantWS)
	}

	// Aliased standalone API file whose name differs from its filename stem is rejected cleanly.
	wsAliasedFile := filepath.Join(root, "workspace", "aliased.yaml")
	write("workspace/aliased.yaml", `version: 1
inputs:
  - path: ./storefront
  - path: ../specs/openapi.yaml
    name: catalog
`)
	if out, err := runCLI(t, "mcp", "--workspace", wsAliasedFile, "--print-config", "--docker", "tessera:local"); err == nil || out != "" || !strings.Contains(err.Error(), "openapi.yaml") {
		t.Fatalf("expected error for aliased standalone file, got out=%q err=%v", out, err)
	}
}

func TestPrintMCPConfigDockerValidationAndLoopbackHint(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	// --docker requires --print-config.
	if out, err := runCLI(t, "mcp", "--local", ".", "--docker", "tessera:local"); err == nil || out != "" || !strings.Contains(err.Error(), "--print-config") {
		t.Fatalf("expected --print-config error, got out=%q err=%v", out, err)
	}
	if out, err := runCLI(t, "mcp", "--docker", "tessera:local"); err == nil || out != "" || !strings.Contains(err.Error(), "--print-config") {
		t.Fatalf("expected --print-config error without --local, got out=%q err=%v", out, err)
	}

	// Invalid image names rejected with empty stdout.
	badImages := []string{
		"",
		"   ",
		"-v",
		"--privileged",
		"tessera local",
		"tessera:local\n",
		"tessera:local\tfoo",
		strings.Repeat("a", 257),
		string([]byte{0xff, 0xfe}),
	}
	for _, img := range badImages {
		if out, err := runCLI(t, "mcp", "--local", ".", "--print-config", "--docker", img); err == nil || out != "" {
			t.Errorf("accepted invalid docker image %q: out=%q err=%v", img, out, err)
		}
	}

	// Explicit --api-key rejected with --docker --print-config.
	if out, err := runCLI(t, "mcp", "--local", ".", "--server", "https://tessera.internal", "--api-key", "secret", "--print-config", "--docker", "tessera:local"); err == nil || out != "" {
		t.Fatalf("accepted --api-key with --docker --print-config: out=%q err=%v", out, err)
	}

	// Loopback --server prints host.docker.internal hint on stderr while keeping stdout pure JSON.
	loopbackCases := []struct {
		server   string
		wantHint string
	}{
		{"http://localhost:9440", "http://host.docker.internal:9440"},
		{"http://127.0.0.1:8080", "http://host.docker.internal:8080"},
		{"http://[::1]:9440", "http://host.docker.internal:9440"},
	}
	for _, tc := range loopbackCases {
		stdout, stderr, err := execCLIWithStreams(t, "mcp", "--local", ".", "--server", tc.server, "--print-config", "--docker", "tessera:local")
		if err != nil {
			t.Fatalf("server %s failed: %v", tc.server, err)
		}
		args := decodeDockerMCPConfig(t, stdout)
		if !strings.Contains(strings.Join(args, " "), "--server "+tc.server) {
			t.Fatalf("missing --server in args: %q", args)
		}
		if !strings.Contains(stderr, tc.wantHint) {
			t.Fatalf("expected stderr hint %q for %s, got %q", tc.wantHint, tc.server, stderr)
		}
	}
}
