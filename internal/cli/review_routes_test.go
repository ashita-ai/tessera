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

	"github.com/ashita-ai/tessera/internal/localreview"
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
	read := func(want error) localreview.Report {
		t.Helper()
		raw := run(want, "--routes", "-f", "json")
		var report localreview.Report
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
	post := func(q string, status int) localreview.Report {
		t.Helper()
		out := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://127.0.0.1/api/v1/explore/review"+q, nil)
		r.Header.Set("X-Tessera-Session", "current")
		handler.ServeHTTP(out, r)
		var body localreview.Report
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

func TestRemovedRouteOffersChangedTestLocationsWithoutChangingGate(t *testing.T) {
	p := newRangeFixture(t)
	const server = "services/catalog/routes.ts"
	const changed = "tests/test_routes.py"
	const testLine = `    ("GET", "/books"),`
	p.write(server, "router.get('/books', list)\nrouter.get('/authors', authors)\n")
	p.write("tests/test_unchanged.py", "client.get('/books')\n")
	p.save()
	p.write(server, "router.get('/authors', authors)\n")
	p.write(changed, "retired = [\n"+testLine+"\n]\n# hidden-test-data")
	read := func(args ...string) localreview.Brief {
		t.Helper()
		raw, err := runCLI(t, append([]string{"review", p.dir, "-f", "brief"}, args...)...)
		var report localreview.Brief
		if err != nil || json.Unmarshal([]byte(raw), &report) != nil || report.Status != "needs_review" || report.Gate != "pass" || len(report.Findings) != 1 || report.Coverage.Breaking != 0 || strings.Contains(raw, "hidden-test-data") {
			t.Fatalf("report %s %v", raw, err)
		}
		return report
	}
	before := read()
	if len(before.Findings[0].Evidence) != 0 {
		t.Fatal("untracked or unchanged test in evidence")
	}
	p.git("add", changed)
	after := read()
	hit := after.Findings[0]
	if hit.ID != before.Findings[0].ID || hit.Rule != "REGISTRATION_MISSING" || len(hit.Evidence) != 1 || hit.Evidence[0].Kind != "test_reference" || hit.Evidence[0].Target != changed+":2" || hit.Evidence[0].Consumer != "" {
		t.Fatalf("%+v", hit)
	}
	head := p.save()
	p.write(changed, "client.post('/books')\n")
	pinned := read("--head", head)
	if len(pinned.Findings[0].Evidence) != 1 || pinned.Findings[0].Evidence[0].Target != changed+":2" {
		t.Fatal(pinned.Findings)
	}
	got := localSession(t, p.dir, []string{`{"name":"tessera_review","arguments":{"freeze":true}}`}, "--head", head)
	var frozen localreview.Brief
	if err := json.Unmarshal(got[0].Result.Structured, &frozen); err != nil || frozen.Gate != "fail" || len(frozen.Findings) != 1 || len(frozen.Findings[0].Evidence) != 1 || frozen.Findings[0].Evidence[0].Kind != "test_reference" {
		t.Fatalf("freeze changed: %s", got[0].Result.Structured)
	}
}
