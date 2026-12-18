package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/usage"
)

func usageHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(key, dir)
	}
	cfg, err := os.UserConfigDir()
	if err != nil || !strings.HasPrefix(cfg, dir) {
		t.Fatal(cfg, err)
	}
	return filepath.Join(cfg, "tessera-usage")
}

func runUsageStdio(t *testing.T, requests string, args ...string) (string, string) {
	t.Helper()
	var out, log strings.Builder
	cmd := NewRootCmd()
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(requests))
	cmd.SetOut(&out)
	cmd.SetErr(&log)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return out.String(), log.String()
}

func TestUsageOptInAndFeedback(t *testing.T) {
	p := newRangeFixture(t)
	p.write("api.yaml", callerSpec)
	sha := p.save()
	t.Chdir(p.dir)
	dir := usageHome(t)
	args := printedArgs(t, "--git-root", "--record-usage")
	if !slices.Contains(args, "--record-usage") {
		t.Fatal(args)
	}
	const requests = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"codex-mcp-client","version":"hidden-value"}}}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","method":"tools/call","params":{"name":"tessera_review"}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tessera_context","arguments":{"query":"hidden-value"}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"file":"hidden-value.go","line":2}}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"hidden-value"}}
{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"tessera_context","arguments":{"query":"books","offset":1}}}
`
	off, log := runUsageStdio(t, requests, "mcp", "--git-root")
	if log != "" || strings.Contains(off, "tessera/call_id") {
		t.Fatal(log, off)
	}
	if out, err := runCLI(t, "usage"); err != nil || !strings.Contains(out, "No calls recorded") {
		t.Fatal(out, err)
	}
	if page, err := runCLI(t, "usage", "-f", "html"); err != nil || !strings.Contains(page, "No calls recorded") || strings.Contains(page, "<progress") {
		t.Fatal(err, "expected opt-in instructions without charts")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	on, log := runUsageStdio(t, requests, args...)
	if log != "" || strings.Count(on, "tessera/call_id") != 3 {
		t.Fatal(log, on)
	}
	out, err := runCLI(t, "usage", "--recent", "5", "-f", "json")
	var r usage.Report
	if err != nil || json.Unmarshal([]byte(out), &r) != nil || r.Total.Calls != 4 || r.Total.Errors != 1 || r.Total.LaterPages != 1 || r.Total.Outcomes["no_matches"] != 1 || r.Total.Outcomes["unresolved"] != 1 || r.Total.Gates["pass"] != 1 || r.Total.Rated != 0 || len(r.Recent) != 4 || r.Recent[0].Client != "codex" || r.Recent[0].Scope != "project" {
		t.Fatal(out, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "calls.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{sha, "hidden-value", "api.yaml", p.dir, "GET /books", "/books", "expected_base"} {
		if strings.Contains(out, v) || strings.Contains(string(data), v) {
			t.Fatalf("found private input %q", v)
		}
	}
	id := r.Recent[0].ID
	if !strings.Contains(on, id) {
		t.Fatal("missing response metadata")
	}
	if _, err := runCLI(t, "usage", "rate", id, "useful"); err != nil {
		t.Fatal(err)
	}
	if out, err := runCLI(t, "usage"); err != nil || !strings.Contains(out, "useful=1") || strings.Contains(out, id) {
		t.Fatal(out, err)
	}
	page, err := runCLI(t, "usage", "-f", "html")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{id, sha, "hidden-value", p.dir, "<script", "ZgotmplZ"} {
		if strings.Contains(page, v) {
			t.Fatalf("unexpected content %q in usage report", v)
		}
	}
	for _, v := range []string{"default-src 'none'", "useful <b>1</b>", "codex", "preflight", "project", r.Through, "1 / 4", "unresolved"} {
		if !strings.Contains(page, v) {
			t.Fatalf("missing %q from report", v)
		}
	}
	if _, err := runCLI(t, "usage", "--recent", "1", "-f", "html"); err == nil {
		t.Fatal("accepted call IDs in HTML mode")
	}
	if _, err := runCLI(t, "usage", "clear"); err == nil {
		t.Fatal("missing confirmation")
	}
	if _, err := runCLI(t, "usage", "clear", "--yes"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "usage", "rate", id, "useful"); !errors.Is(err, usage.ErrUnknown) {
		t.Fatal(err)
	}
}

func TestUsageFailureLeavesAnalysisAlone(t *testing.T) {
	dir := usageHome(t)
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	const calls = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_service_map"}}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tessera_service_map"}}
`
	out, log := runUsageStdio(t, calls, "mcp", "--db", "sqlite://:memory:", "--record-usage")
	control, _ := runUsageStdio(t, calls, "mcp", "--db", "sqlite://:memory:")
	if out != control || strings.Count(log, "Recording disabled") != 1 || strings.Contains(log, dir) || strings.Count(out, "structuredContent") != 2 {
		t.Fatal(out, control, log)
	}
}

func TestUsageInvalidOptions(t *testing.T) {
	usageHome(t)
	for _, args := range [][]string{{"usage", "--days", "0"}, {"usage", "--days", "31"}, {"usage", "--recent", "-1"}, {"usage", "--recent", "101"}, {"usage", "-f", "markdown"}, {"mcp", "--local", ".", "--print-config", "--docker", "test", "--record-usage"}} {
		if out, err := runCLI(t, args...); err == nil || out != "" {
			t.Fatalf("accepted %q %s", args, out)
		}
	}
}
