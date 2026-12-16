package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func createInitSampleRepo(t *testing.T, withGit bool) string {
	t.Helper()
	var dir string
	if withGit {
		p := newRangeFixture(t)
		p.write("services/catalog/openapi.yaml", callerSpec)
		p.write("services/storefront/client.ts", "fetch('http://catalog/books/42')\n")
		p.save()
		dir = p.dir
	} else {
		p := rangeFixture{t: t, dir: t.TempDir()}
		p.write("services/catalog/openapi.yaml", callerSpec)
		p.write("services/storefront/client.ts", "fetch('http://catalog/books/42')\n")
		dir = p.dir
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func snapshotDirFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestInitReadOnlyPreview(t *testing.T) {
	dir := createInitSampleRepo(t, true)
	before := snapshotDirFiles(t, dir)

	stdout, stderr, err := execCLIWithStreams(t, "init", dir)
	if err != nil {
		t.Fatalf("init preview failed: %v (stderr=%q)", err, stderr)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr: %q", stderr)
	}

	// Verify zero files were created or modified.
	after := snapshotDirFiles(t, dir)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("preview modified disk:\nbefore=%v\nafter=%v", before, after)
	}

	for _, want := range []string{
		"Tessera Init: " + filepath.Base(dir),
		"Git: ready (HEAD)",
		"Preview only",
		`"mcpServers"`,
		`"tessera"`,
		agentsGuidanceMarker,
		"tessera_preflight",
		"tessera_watch",
		"tessera explore .",
		"tessera init --ci",
		"tessera init --agents",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("preview output missing %q:\n%s", want, stdout)
		}
	}

	// Extract the printed mcpServers JSON block and verify it is valid JSON with expected args.
	start := strings.Index(stdout, "{\n")
	end := strings.Index(stdout, "\n}\n")
	if start < 0 || end < 0 || end <= start {
		t.Fatalf("could not locate MCP JSON block in output:\n%s", stdout)
	}
	mcpBlock := stdout[start : end+2]
	var cfg struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(mcpBlock), &cfg); err != nil {
		t.Fatalf("invalid MCP JSON block: %v\n%s", err, mcpBlock)
	}
	srv, ok := cfg.Servers["tessera"]
	if !ok {
		t.Fatalf("missing tessera server in MCP config: %+v", cfg)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"mcp", "--local", dir}
	if srv.Command != exe || !reflect.DeepEqual(srv.Args, wantArgs) {
		t.Fatalf("unexpected MCP config: command=%q args=%q (want exe=%q args=%q)", srv.Command, srv.Args, exe, wantArgs)
	}
}

func TestInitDefaultCurrentDirAndJSON(t *testing.T) {
	// Test both a Git repository and a non-Git directory with -f json.
	gitDir := createInitSampleRepo(t, true)
	t.Chdir(gitDir)

	stdout, stderr, err := execCLIWithStreams(t, "init", "-f", "json")
	if err != nil {
		t.Fatalf("init -f json failed: %v (stderr=%q)", err, stderr)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr: %q", stderr)
	}

	var res struct {
		Directory     string          `json:"directory"`
		Services      int             `json:"services"`
		Contracts     int             `json:"contracts"`
		Dependencies  int             `json:"dependencies"`
		GitReady      bool            `json:"git_ready"`
		CIExists      bool            `json:"ci_exists"`
		AgentsReady   bool            `json:"agents_ready"`
		AgentsFile    string          `json:"agents_file"`
		MCPConfig     json.RawMessage `json:"mcp_config"`
		AgentsSnippet string          `json:"agents_snippet"`
		WrittenFiles  []string        `json:"written_files"`
		SkippedFiles  []string        `json:"skipped_files"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, stdout)
	}
	if res.Directory != gitDir {
		t.Errorf("directory = %q, want %q", res.Directory, gitDir)
	}
	if res.Services < 1 || res.Contracts < 1 {
		t.Errorf("expected discovered services and contracts, got services=%d contracts=%d", res.Services, res.Contracts)
	}
	if !res.GitReady {
		t.Errorf("expected git_ready=true for git repo")
	}
	if res.CIExists || res.AgentsReady {
		t.Errorf("expected ci_exists=false and agents_ready=false, got ci=%v agents=%v", res.CIExists, res.AgentsReady)
	}
	if res.AgentsFile != "AGENTS.md" {
		t.Errorf("agents_file = %q, want AGENTS.md", res.AgentsFile)
	}
	if !strings.Contains(res.AgentsSnippet, agentsGuidanceMarker) || !strings.Contains(res.AgentsSnippet, "tessera_preflight") {
		t.Errorf("unexpected agents_snippet: %q", res.AgentsSnippet)
	}
	if res.WrittenFiles == nil || len(res.WrittenFiles) != 0 {
		t.Errorf("expected written_files=[], got %#v", res.WrittenFiles)
	}
	if res.SkippedFiles == nil || len(res.SkippedFiles) != 0 {
		t.Errorf("expected skipped_files=[], got %#v", res.SkippedFiles)
	}
	if !strings.Contains(stdout, `"written_files": []`) {
		t.Errorf("expected empty JSON array for written_files:\n%s", stdout)
	}
	if !json.Valid(res.MCPConfig) || !strings.Contains(string(res.MCPConfig), `"mcpServers"`) {
		t.Errorf("invalid mcp_config: %s", string(res.MCPConfig))
	}

	// Non-git directory reports git_ready=false without failing.
	noGitDir := createInitSampleRepo(t, false)
	stdout, stderr, err = execCLIWithStreams(t, "init", noGitDir, "--format", "json")
	if err != nil {
		t.Fatalf("init non-git failed: %v (stderr=%q)", err, stderr)
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("invalid JSON for non-git: %v\n%s", err, stdout)
	}
	if res.GitReady {
		t.Errorf("expected git_ready=false for non-git dir")
	}
	if res.Services < 1 || res.Contracts < 1 {
		t.Errorf("expected discovered services/contracts in non-git dir, got %d/%d", res.Services, res.Contracts)
	}
}

func TestInitDockerAndServerOptions(t *testing.T) {
	dir := createInitSampleRepo(t, false)
	t.Setenv("TESSERA_API_KEY", "tsr_INIT_CANARY_SECRET")

	// Loopback server + --docker emits host.docker.internal hint and TESSERA_API_KEY note on stderr,
	// keeps stdout valid JSON, and never leaks TESSERA_API_KEY.
	stdout, stderr, err := execCLIWithStreams(t,
		"init", dir,
		"--docker", "tessera:local",
		"--server", "http://127.0.0.1:9440",
		"-f", "json",
	)
	if err != nil {
		t.Fatalf("init docker+loopback failed: %v (stderr=%q)", err, stderr)
	}
	if strings.Contains(stdout, "tsr_INIT_CANARY_SECRET") || strings.Contains(stderr, "tsr_INIT_CANARY_SECRET") {
		t.Fatalf("secret leaked! stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(stderr, "TESSERA_API_KEY") {
		t.Errorf("expected TESSERA_API_KEY reminder on stderr, got %q", stderr)
	}
	if !strings.Contains(stderr, "http://host.docker.internal:9440") {
		t.Errorf("expected loopback host.docker.internal hint on stderr, got %q", stderr)
	}

	var res struct {
		MCPConfig json.RawMessage `json:"mcp_config"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("invalid JSON stdout: %v\n%s", err, stdout)
	}
	args := decodeDockerMCPConfig(t, string(res.MCPConfig))
	want := []string{
		"run", "--rm", "-i",
		"-v", dir + ":/workspace:ro",
		"tessera:local",
		"mcp", "--local", "/workspace",
		"--server", "http://127.0.0.1:9440",
	}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("docker MCP args:\ngot:  %q\nwant: %q", args, want)
	}

	// Remote HTTPS server with trailing slash + --environment does not emit loopback hint.
	stdout, stderr, err = execCLIWithStreams(t,
		"init", dir,
		"--docker", "ghcr.io/ashita-ai/tessera:v2",
		"--server", "https://tessera.internal/",
		"--environment", "production",
		"-f", "json",
	)
	if err != nil {
		t.Fatalf("init docker+remote failed: %v (stderr=%q)", err, stderr)
	}
	if strings.Contains(stderr, "host.docker.internal") {
		t.Errorf("unexpected loopback hint for remote server: %q", stderr)
	}
	if !strings.Contains(stderr, "TESSERA_API_KEY") {
		t.Errorf("expected TESSERA_API_KEY reminder on stderr, got %q", stderr)
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("invalid JSON stdout: %v", err)
	}
	args = decodeDockerMCPConfig(t, string(res.MCPConfig))
	wantRemote := []string{
		"run", "--rm", "-i",
		"-v", dir + ":/workspace:ro",
		"ghcr.io/ashita-ai/tessera:v2",
		"mcp", "--local", "/workspace",
		"--server", "https://tessera.internal",
		"--environment", "production",
	}
	if !reflect.DeepEqual(args, wantRemote) {
		t.Fatalf("remote docker MCP args:\ngot:  %q\nwant: %q", args, wantRemote)
	}
}

func TestInitCIWriteAndForce(t *testing.T) {
	dir := createInitSampleRepo(t, true)
	workflowPath := filepath.Join(dir, ".github", "workflows", "tessera.yml")

	// First run creates .github/workflows/tessera.yml.
	stdout, stderr, err := execCLIWithStreams(t, "init", dir, "--ci", "-f", "json")
	if err != nil {
		t.Fatalf("init --ci failed: %v (stderr=%q)", err, stderr)
	}
	data, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatalf("workflow file not written: %v", err)
	}
	if string(data) != ciWorkflowTemplate {
		t.Fatalf("workflow content mismatch:\ngot:\n%s\nwant:\n%s", string(data), ciWorkflowTemplate)
	}
	var res struct {
		CIExists     bool     `json:"ci_exists"`
		WrittenFiles []string `json:"written_files"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatal(err)
	}
	if !res.CIExists || !reflect.DeepEqual(res.WrittenFiles, []string{".github/workflows/tessera.yml"}) {
		t.Fatalf("unexpected result: %+v", res)
	}

	// Modify file and ensure second run without --force fails without touching it or writing AGENTS.md.
	const customWorkflow = "name: Custom Workflow\n"
	if err := os.WriteFile(workflowPath, []byte(customWorkflow), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runCLI(t, "init", dir, "--ci", "--agents"); err == nil || out != "" || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected --force conflict error, got out=%q err=%v", out, err)
	}
	got, err := os.ReadFile(workflowPath)
	if err != nil || string(got) != customWorkflow {
		t.Fatalf("existing workflow was corrupted: %q %v", string(got), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("AGENTS.md should not have been created when --ci failed precondition")
	}

	// Second run with --force overwrites cleanly.
	if _, stderr, err := execCLIWithStreams(t, "init", dir, "--ci", "--force"); err != nil {
		t.Fatalf("init --ci --force failed: %v (stderr=%q)", err, stderr)
	}
	got, err = os.ReadFile(workflowPath)
	if err != nil || string(got) != ciWorkflowTemplate {
		t.Fatalf("--force did not overwrite workflow: %q %v", string(got), err)
	}
}

func TestInitAgentsCreateAppendIdempotentAndCustomFile(t *testing.T) {
	// 1. Create AGENTS.md when missing.
	dir := createInitSampleRepo(t, false)
	agentsPath := filepath.Join(dir, "AGENTS.md")

	stdout, stderr, err := execCLIWithStreams(t, "init", dir, "--agents", "-f", "json")
	if err != nil {
		t.Fatalf("init --agents create failed: %v (stderr=%q)", err, stderr)
	}
	got, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	wantCreated := agentsGuidanceSnippet + "\n"
	if string(got) != wantCreated {
		t.Fatalf("created AGENTS.md mismatch:\ngot:\n%q\nwant:\n%q", string(got), wantCreated)
	}
	var res struct {
		AgentsReady  bool     `json:"agents_ready"`
		WrittenFiles []string `json:"written_files"`
		SkippedFiles []string `json:"skipped_files"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatal(err)
	}
	if !res.AgentsReady || !reflect.DeepEqual(res.WrittenFiles, []string{"AGENTS.md"}) || len(res.SkippedFiles) != 0 {
		t.Fatalf("unexpected create result: %+v", res)
	}

	// 2. Second run is an idempotent no-op (does not duplicate snippet).
	stdout, _, err = execCLIWithStreams(t, "init", dir, "--agents", "-f", "json")
	if err != nil {
		t.Fatalf("second init --agents failed: %v", err)
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatal(err)
	}
	if !res.AgentsReady || len(res.WrittenFiles) != 0 || !reflect.DeepEqual(res.SkippedFiles, []string{"AGENTS.md"}) {
		t.Fatalf("expected skipped AGENTS.md on second run, got: %+v", res)
	}
	gotAfter, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotAfter) != wantCreated {
		t.Fatalf("second run altered AGENTS.md:\ngot:\n%q\nwant:\n%q", string(gotAfter), wantCreated)
	}
	if count := strings.Count(string(gotAfter), agentsGuidanceMarker); count != 1 {
		t.Fatalf("expected marker count 1, got %d", count)
	}

	// 3. Append cleanly to existing file preserving original content verbatim (no trailing newline).
	claudePath := filepath.Join(dir, "CLAUDE.md")
	const origNoNewline = "# Existing Instructions\n\nKeep tests green."
	if err := os.WriteFile(claudePath, []byte(origNoNewline), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = execCLIWithStreams(t, "init", dir, "--agents", "--agents-file", "CLAUDE.md")
	if err != nil {
		t.Fatalf("init --agents --agents-file CLAUDE.md failed: %v", err)
	}
	if !strings.Contains(stdout, "Written:    CLAUDE.md") {
		t.Errorf("expected Written: CLAUDE.md in output:\n%s", stdout)
	}
	gotClaude, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	wantAppended := origNoNewline + "\n\n" + agentsGuidanceSnippet + "\n"
	if string(gotClaude) != wantAppended {
		t.Fatalf("appended CLAUDE.md mismatch:\ngot:\n%q\nwant:\n%q", string(gotClaude), wantAppended)
	}
	// Verify permissions were preserved.
	info, err := os.Stat(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("expected mode 0600 preserved, got %o", info.Mode().Perm())
	}

	// 4. Append cleanly to existing file with trailing single newline.
	nestedPath := filepath.Join(dir, "docs", "AGENT.md")
	if err := os.MkdirAll(filepath.Dir(nestedPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const origWithNewline = "# Notes\n"
	if err := os.WriteFile(nestedPath, []byte(origWithNewline), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := execCLIWithStreams(t, "init", dir, "--agents", "--agents-file", "docs/AGENT.md"); err != nil {
		t.Fatalf("nested --agents-file failed: %v", err)
	}
	gotNested, err := os.ReadFile(nestedPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotNested) != origWithNewline+"\n"+agentsGuidanceSnippet+"\n" {
		t.Fatalf("nested append mismatch:\ngot:\n%q", string(gotNested))
	}
}

func TestInitAgentsPathSecurity(t *testing.T) {
	dir := createInitSampleRepo(t, true)
	outside := filepath.Join(t.TempDir(), "escape.md")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Symlinked file inside repo pointing outside.
	symlinkFile := filepath.Join(dir, "SYMLINK.md")
	if err := os.Symlink(outside, symlinkFile); err != nil {
		t.Fatal(err)
	}
	// Symlinked directory inside repo pointing outside.
	outsideDir := t.TempDir()
	symlinkDir := filepath.Join(dir, "linked-docs")
	if err := os.Symlink(outsideDir, symlinkDir); err != nil {
		t.Fatal(err)
	}
	// Existing real directory at target.
	subDir := filepath.Join(dir, "real-dir")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	badPaths := []string{
		"",
		"   ",
		".",
		"..",
		"../escape.md",
		"docs/../../escape.md",
		"/abs/path.md",
		filepath.Join(dir, "AGENTS.md"),
		".git",
		".git/foo",
		".git/hooks/pre-commit",
		".GIT/config",
		"sub/.git/foo",
		`..\escape.md`,
		"docs/",
		"AGENTS.md\n",
		"SYMLINK.md",
		"linked-docs/AGENTS.md",
		"real-dir",
	}
	for _, p := range badPaths {
		out, err := runCLI(t, "init", dir, "--agents", "--agents-file", p)
		if err == nil || out != "" {
			t.Errorf("accepted unsafe --agents-file %q: out=%q err=%v", p, out, err)
		}
	}

	// Confirm outside file was never modified.
	gotOutside, err := os.ReadFile(outside)
	if err != nil || string(gotOutside) != "secret" {
		t.Fatalf("outside file modified: %q %v", string(gotOutside), err)
	}

	// Symlinked .github/workflows/tessera.yml is also rejected even with --force.
	if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, ".github", "workflows", "tessera.yml")); err != nil {
		t.Fatal(err)
	}
	if out, err := runCLI(t, "init", dir, "--ci", "--force"); err == nil || out != "" {
		t.Fatalf("accepted symlinked workflow target: out=%q err=%v", out, err)
	}
}

func TestInitValidationErrors(t *testing.T) {
	dir := createInitSampleRepo(t, false)
	regularFile := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(regularFile, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args []string
	}{
		{"missing dir", []string{"init", filepath.Join(dir, "does-not-exist")}},
		{"empty dir arg", []string{"init", ""}},
		{"file not dir", []string{"init", regularFile}},
		{"too many args", []string{"init", dir, dir}},
		{"invalid format table", []string{"init", dir, "--format", "table"}},
		{"invalid format yaml", []string{"init", dir, "-f", "yaml"}},
		{"empty docker image", []string{"init", dir, "--docker", ""}},
		{"flag-like docker image", []string{"init", dir, "--docker", "--privileged"}},
		{"docker image with space", []string{"init", dir, "--docker", "tessera local"}},
		{"docker image too long", []string{"init", dir, "--docker", strings.Repeat("a", 257)}},
		{"empty server", []string{"init", dir, "--server", ""}},
		{"ftp server", []string{"init", dir, "--server", "ftp://tessera.internal"}},
		{"server with credentials", []string{"init", dir, "--server", "https://user:pass@tessera.internal"}},
		{"server with query", []string{"init", dir, "--server", "https://tessera.internal?foo=bar"}},
		{"environment without server", []string{"init", dir, "--environment", "production"}},
		{"whitespace-only environment", []string{"init", dir, "--server", "https://tessera.internal", "--environment", "   "}},
		{"invalid environment control", []string{"init", dir, "--server", "https://tessera.internal", "--environment", "prod\nenv"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runCLI(t, tc.args...)
			if err == nil || out != "" {
				t.Errorf("expected error and empty stdout for %v, got out=%q err=%v", tc.args, out, err)
			}
		})
	}
}
