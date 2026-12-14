package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewMissingSourceRoutes(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	dir := filepath.Join(repo, "store project")
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	const routes = "services/catalog/routes.ts"
	const spec = "services/catalog/openapi.yaml"
	const client = "services/reader/api.ts"
	const get = "router.get('/books/:id', read)\n"
	const remove = "router.delete('/books/:id', remove)\n"
	write(routes, get+remove)
	write(client, "fetch('/books/42')\n")
	write(spec, callerSpec)
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "initial")
	commit := git("rev-parse", "HEAD")
	run := func(want error, args ...string) string {
		t.Helper()
		cmd := NewRootCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(append([]string{"review", dir}, args...))
		if err := cmd.Execute(); !errors.Is(err, want) {
			t.Fatalf("review: %v, expected %v, output %s", err, want, out.String())
		}
		return out.String()
	}
	read := func(want error) reviewReport {
		t.Helper()
		raw := run(want, "--routes", "-f", "json")
		var report reviewReport
		if err := json.Unmarshal([]byte(raw), &report); err != nil || report.RouteScan == nil || report.RouteScan.Commit != commit || report.RouteScan.Error != "" || report.RouteScan.Removed == nil {
			t.Fatalf("route review: %s, %v", raw, err)
		}
		return report
	}
	if len(read(nil).RouteScan.Removed) != 0 {
		t.Fatal("clean branch lost routes")
	}
	write(routes, remove)
	write("services/catalog/replacement.ts", get)
	if output := run(nil, "--callers", "-f", "json"); strings.Contains(output, "route_scan") {
		t.Fatal("unexpected source scan")
	}
	report := read(nil)
	if len(report.Files) != 0 || report.Breaking != 0 || len(report.RouteScan.Removed) != 1 {
		t.Fatalf("wrong advisory: %+v", report.RouteScan)
	}
	r := report.RouteScan.Removed[0]
	if r.Location != routes+":1" || r.SpecPath != spec || r.Operation != "GET /books/{id}" || len(r.Callers) != 1 || r.Callers[0].Evidence != client+":1" {
		t.Fatalf("missing source or caller evidence: %+v", r)
	}
	if output := run(nil, "--routes"); !strings.Contains(output, "advisory") || !strings.Contains(output, client+":1") {
		t.Fatal(output)
	}
	// A caller and a route can disappear together. Keep the contract
	// verdict and the registered-source finding distinct.
	write(client, "")
	write(spec, strings.Replace(callerSpec, "    get: {}\n", "", 1))
	both := read(ErrBreaking)
	if both.Breaking != 1 || len(both.Files[0].Callers) != 1 || len(both.RouteScan.Removed) != 1 || len(both.RouteScan.Removed[0].Callers) != 1 {
		t.Fatalf("missing evidence: %+v", both)
	}
	handler := localRangeHandler(dir, "HEAD", "")
	post := func(q string, status int) reviewReport {
		t.Helper()
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, httptest.NewRequest("POST", "http://127.0.0.1/api/v1/explore/review"+q, nil))
		var body reviewReport
		if out.Code != status || json.Unmarshal(out.Body.Bytes(), &body) != nil {
			t.Fatalf("local review: %d %s", out.Code, out.Body)
		}
		return body
	}
	post("?routes=true&base=HEAD", 400)
	if post("", 200).RouteScan != nil || len(post("?routes=true", 200).RouteScan.Removed) != 1 {
		t.Fatal("expected explicit route check")
	}
	git("add", "store project/services/catalog/replacement.ts")
	write("services/catalog/replacement.ts", strings.Replace(get, ":id", ":key", 1))
	if got := post("?routes=true", 200); got.Breaking != 1 || len(got.RouteScan.Removed) != 0 {
		t.Fatalf("moved route missing: %+v", got.RouteScan)
	}
	write(spec, callerSpec)
	git("update-index", "--skip-worktree", "store project/"+routes)
	if scan := post("?routes=true", 200).RouteScan; scan == nil || !strings.Contains(scan.Error, "skip-worktree") || len(scan.Removed) != 0 {
		t.Fatalf("incomplete tree: %+v", scan)
	}
}
