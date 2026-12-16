package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

const impactHost = "127.0.0.1:8143"

func impactRequest(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "http://"+impactHost+"/api/v1/explore/impact", strings.NewReader(body))
	r.Header.Set("Origin", "http://"+impactHost)
	r.Header.Set("X-Tessera-Session", "current")
	return r
}

func impactHandler(dir, head string) http.Handler {
	return localExploreHandler(impactHost, http.NotFoundHandler(), []byte("{}"), localSessionHandler(dir, "HEAD", head, "current"))
}

func TestExploreImpactGuards(t *testing.T) {
	// This checkout is unavailable. Only an authorized, well-formed request
	// should reach the scan and its response must not include the local path.
	dir := filepath.Join(t.TempDir(), "private-project")
	h := impactHandler(dir, "")
	const file = `{"file":"private-project.go"}`
	check := func(h http.Handler, r *http.Request, status int, code string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Body.String(), code) || strings.Contains(w.Body.String(), "private-project") {
			t.Errorf("expected %d %s, got %d %s", status, code, w.Code, w.Body.String())
		}
	}
	r := impactRequest(file)
	r.Header.Set("Origin", "http://other.invalid")
	check(h, r, 403, "")
	r = impactRequest(file)
	r.Host = "other.invalid"
	check(h, r, 403, "")
	r = impactRequest(file)
	r.Method = http.MethodGet
	check(h, r, 404, "")
	check(localExploreHandler(impactHost, http.NotFoundHandler(), []byte("{}"), nil), impactRequest(file), 404, "")
	for _, values := range [][]string{nil, {"other"}, {"current", "other"}} {
		r := impactRequest(file)
		r.Header["X-Tessera-Session"] = values
		check(h, r, 409, "IMPACT_SESSION")
	}
	r = impactRequest(file)
	r.URL.RawQuery = "head=HEAD"
	check(h, r, 409, "IMPACT_SESSION")
	check(h, impactRequest(file), 422, "IMPACT_UNAVAILABLE")
	for _, body := range []string{
		"", "{}", "[]", "null", file + "{}", file + strings.Repeat(" ", 4096), "{\"file\":\"\xff\"}",
		`{"File":"x"}`, `{"file":"x","fi\u006ce":"y"}`, `{"file":null}`, `{"file":42}`,
		`{"file":"/private-project"}`, `{"file":"../x"}`, `{"file":".git/config"}`, `{"file":"a\\b"}`,
		`{"file":"x","line":0}`, `{"file":"x","line":null}`, `{"file":"x","line":"1"}`,
		`{"file":"x","line":1.5}`, `{"file":"x","offset":-1}`, `{"file":"x","line":2147483648}`,
		`{"file":"x","offset":null}`, `{"file":"x","offset":0,"offset":1}`,
		`{"file":"x","limit":1}`, `{"file":"x","command":"version"}`, `{"file":"x","head":"HEAD"}`,
	} {
		check(h, impactRequest(body), 400, "IMPACT_ARGUMENTS")
	}
}

func TestExploreImpactPinnedPagingAndRefresh(t *testing.T) {
	p := newRangeFixture(t)
	const spec = "services/catalog/openapi.yaml"
	const file = `{"file":"services/catalog/openapi.yaml"}`
	p.write(spec, callerSpec+"  /extra:\n    get: {}\n    post: {}\n    patch: {}\n    delete: {}\n")
	p.write("services/reader/client.ts", "fetch('/books/7?token=private-data')")
	p.write("notes.txt", "private-data")
	head := p.save()
	pinned, live := impactHandler(p.dir, head), impactHandler(p.dir, "")
	query := func(t *testing.T, h http.Handler, body string) localreview.ImpactReport {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, impactRequest(body))
		var got localreview.ImpactReport
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &got) != nil || strings.Contains(w.Body.String(), p.dir) || strings.Contains(w.Body.String(), "private-data") {
			t.Fatalf("unsafe or invalid response %d %s", w.Code, w.Body.String())
		}
		return got
	}
	first := query(t, pinned, file)
	if first.Commit != head || first.Scope != "commit" || first.Total != 7 || len(first.Results) != 5 || first.NextOffset != 5 {
		t.Fatal(first)
	}
	if before := query(t, live, file); before.Scope != "working_tree" || before.Commit != "" || before.Total != 7 {
		t.Fatal(before)
	}
	p.write(spec, callerSpec)
	status := p.git("status", "--porcelain")
	t.Run("pinned page requires no second Git scan", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		second := query(t, pinned, `{"file":"services/catalog/openapi.yaml","offset":5}`)
		if second.Commit != head || second.Total != 7 || len(second.Results) != 2 || second.NextOffset != 0 {
			t.Fatal(second)
		}
	})
	if after := query(t, live, file); after.Total != 3 {
		t.Fatal(after)
	}
	line := query(t, live, `{"file":"services/catalog/openapi.yaml","line":5,"offset":0}`)
	if line.Total != 1 || len(line.Results) != 1 || line.Results[0].Operation != "GET /books/{id}" || !slices.Equal(line.Results[0].MatchedBy, []string{"contract"}) || len(line.Results[0].Calls) != 1 {
		t.Fatal(line)
	}
	if other := query(t, live, `{"file":"notes.txt"}`); other.Status != "unresolved" || other.Total != 0 {
		t.Fatal(other)
	}
	if after := p.git("status", "--porcelain"); after != status {
		t.Fatalf("changed checkout: %q -> %q", status, after)
	}
}

type impactWriter struct {
	*httptest.ResponseRecorder
	onWrite func()
}

func (w impactWriter) Write(data []byte) (int, error) {
	w.onWrite()
	return w.ResponseRecorder.Write(data)
}

func TestExploreImpactSharesReviewLock(t *testing.T) {
	h := impactHandler(t.TempDir(), "")
	during := httptest.NewRecorder()
	w := impactWriter{httptest.NewRecorder(), func() {
		r := httptest.NewRequest(http.MethodPost, "http://"+impactHost+"/api/v1/explore/review", nil)
		r.Header.Set("X-Tessera-Session", "current")
		h.ServeHTTP(during, r)
	}}
	h.ServeHTTP(w, impactRequest(`{"file":"a.go"}`))
	if w.Code != 200 || during.Code != 409 || !strings.Contains(during.Body.String(), "REVIEW_RUNNING") {
		t.Fatalf("impact: %d %s, concurrent review: %d %s", w.Code, w.Body.String(), during.Code, during.Body.String())
	}
}
