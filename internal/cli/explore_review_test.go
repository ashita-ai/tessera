package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func localRangeHandler(dir, base, head string) http.Handler {
	return localSessionHandler(dir, base, head, "current")
}

func localSessionHandler(dir, base, head, session string) http.Handler {
	return (&localProject{dir: dir, base: base, head: head, sourceOnly: base == ""}).sessionHandler(session)
}

func TestExploreReviewUsesLocalWorkingTree(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s, %v", args, output, err)
		}
		return strings.TrimSpace(string(output))
	}
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const spec = "services/catalog/openapi.yaml"
	const addr = "127.0.0.1:8118"
	const endpoint = "http://" + addr + "/api/v1/explore/review"
	const snapshot = `{"path":"initial"}`
	git("init", "-q")
	write(spec, callerSpec)
	write("services/reader/api.ts", "fetch('/books/42')\n")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "initial")
	commit := git("rev-parse", "HEAD")
	base := "HEAD"
	handler := localExploreHandler(addr, http.NotFoundHandler(), []byte(snapshot), localRangeHandler(dir, base, ""))
	request := func(method, url, origin, body string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("X-Tessera-Session", "current")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		if reply.Code != status || bytes.Contains(reply.Body.Bytes(), []byte(dir)) {
			t.Fatalf("%s %s: %d %s", method, url, reply.Code, reply.Body)
		}
		if status == 200 && reply.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("live review must not be cached")
		}
		return reply.Body.Bytes()
	}
	review := func() reviewReport {
		t.Helper()
		var result reviewReport
		if err := json.Unmarshal(request("POST", endpoint, "http://"+addr, "", 200), &result); err != nil {
			t.Fatal(err)
		}
		if result.BaseCommit != commit || result.Base != base {
			t.Fatalf("unexpected baseline: %+v", result)
		}
		return result
	}
	request("POST", endpoint, "https://other.example", "", 403)
	request("POST", strings.Replace(endpoint, addr, "localhost", 1), "", "", 403)
	request("POST", endpoint+"?dir=other", "", "", 400)
	request("POST", endpoint, "", `{"base":"different"}`, 400)
	request("GET", endpoint, "", "", 404)
	if report := review(); len(report.Files) != 0 || report.CallerScan != nil {
		t.Fatalf("unexpected changes: %+v", report)
	}
	write(spec, strings.Replace(callerSpec, "    get: {}\n", "", 1))
	if report := review(); report.Breaking != 1 || len(report.Files) != 1 || len(report.Files[0].Callers) != 1 || report.Files[0].Callers[0].Consumer != "reader" {
		t.Fatalf("missing caller in live review: %+v", report)
	}
	write(spec, "[")
	if report := review(); report.Invalid != 1 || len(report.Files) != 1 || report.Files[0].Error == "" {
		t.Fatalf("invalid edit lost: %+v", report)
	}
	write(spec, callerSpec)
	if report := review(); len(report.Files) != 0 || report.Breaking != 0 {
		t.Fatalf("stale review result: %+v", report)
	}
	// The branch can advance while the map stays open. The original
	// reader was replaced, and the new one issues a different request.
	git("rm", "services/reader/api.ts")
	write("services/editor/api.ts", "fetch('/books/42', {method:'DELETE'})\n")
	git("add", "services/editor")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "replace caller")
	commit = git("rev-parse", "HEAD")
	write(spec, strings.Replace(callerSpec, "    get: {}\n", "", 1))
	if report := review(); len(report.Files) != 1 || len(report.Files[0].Callers) != 0 {
		t.Fatalf("old reader survived a new base commit: %+v", report)
	}
	write(spec, strings.Replace(callerSpec, "    delete: {}\n", "", 1))
	if report := review(); len(report.Files) != 1 || len(report.Files[0].Callers) != 1 || report.Files[0].Callers[0].Consumer != "editor" {
		t.Fatalf("new caller missing for a subsequent edit: %+v", report)
	}
	if s := string(request("GET", "http://"+addr+"/api/v1/explore/scan", "", "", 200)); s != snapshot {
		t.Fatalf("startup scan changed: %s", s)
	}
	handler = localExploreHandler(addr, http.NotFoundHandler(), []byte(snapshot), localRangeHandler(dir, "now-missing", ""))
	request("POST", endpoint, "", "", 422)
	handler = localExploreHandler(addr, http.NotFoundHandler(), []byte(snapshot), nil)
	request("POST", endpoint, "", "", 404)
}

func TestExploreRejectsUnavailableBase(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{dir, "--base", "missing-revision"}, {"--k8s", "-", "--base", "HEAD"}} {
		_, err := runCLI(t, append([]string{"explore"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "--base") {
			t.Fatalf("expected base error for %v, got %v", args, err)
		}
	}
}

func TestExplorePagesHintsWithoutExpandingAgentBrief(t *testing.T) {
	p := newRangeFixture(t)
	const path = "catalog/openapi.yaml"
	const header = "openapi: 3.0.3\npaths:\n"
	before := header
	for i := 0; i < 103; i++ {
		before += fmt.Sprintf("  /operation%03d: {get: {}}\n", i)
	}
	p.write(path, before)
	p.save()
	p.write(path, header+missingPointer)
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "http://127.0.0.1/api/v1/explore/review", nil)
	req.Header.Set("X-Tessera-Session", "current")
	localRangeHandler(p.dir, "HEAD", "").ServeHTTP(recorder, req)
	var got struct {
		reviewReport
		Brief reviewBrief `json:"brief"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil || len(got.Files) != 1 || len(got.Brief.Findings) != 1 || got.Brief.Gate != "fail" {
		t.Fatalf("response %v %.300s", err, recorder.Body.String())
	}
	shown, brief := got.Files[0].Partial, got.Brief.Findings[0].Partial
	if shown == nil || len(shown.Hints) != 100 || shown.Omitted != 3 || brief == nil || len(brief.Hints) != 5 || brief.Next != 5 || brief.Omitted != 98 {
		t.Fatalf("different paging expected %.300s", recorder.Body.String())
	}
}

func TestExploreRejectsStaleReviewSessions(t *testing.T) {
	// Reject stale sessions before checking Git, listing history or pinning a freeze.
	p := newRangeFixture(t)
	p.write("openapi.yaml", callerSpec)
	p.save()
	project := &localProject{dir: p.dir, base: "HEAD"}
	h := project.sessionHandler("current")
	for _, suffix := range []string{"history", "review", "review?routes=true", "review?freeze=true", "review?history=" + strings.Repeat("a", 40)} {
		for _, headers := range [][]string{nil, {"previous"}, {"current", "current"}, {"previous", "current"}} {
			req := httptest.NewRequest("POST", "/api/v1/explore/"+suffix, nil)
			for _, v := range headers {
				req.Header.Add("X-Tessera-Session", v)
			}
			out := httptest.NewRecorder()
			h.ServeHTTP(out, req)
			if out.Code != http.StatusConflict || !strings.Contains(out.Body.String(), "REVIEW_SESSION") || project.frozenBase != "" || len(project.listed) > 0 {
				t.Fatalf("%s %v: %d %s", suffix, headers, out.Code, out.Body)
			}
		}
	}
}
