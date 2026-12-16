package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestHistoryPairsAreBoundToSession(t *testing.T) {
	p := newRangeFixture(t)
	const original = "package api\ntype Message struct { Query string `json:\"query\"` }"
	p.write("api.go", original)
	first := p.save()
	p.write("api.go", strings.Replace(original, "query", "term", 1))
	revision := p.save()
	p.write("notes", "no schema changed")
	unrelated := p.save()
	p.write("catalog.yaml", callerSpec)
	addition := p.save()
	p.write("catalog.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	last := p.save()
	p.write("api.go", "invalid")
	unlisted := p.save()
	p.write("api.go", original)
	before := p.git("status", "--porcelain")
	const addr = "127.0.0.1:8118"
	h := localExploreHandler(addr, http.NotFoundHandler(), []byte("{}"), localRangeHandler(p.dir, addition, last))
	req := func(path string, want int, result any) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://"+addr+"/api/v1/explore/"+path, nil)
		r.Header.Set("X-Tessera-Session", "current")
		h.ServeHTTP(w, r)
		if w.Code != want || result != nil && json.Unmarshal(w.Body.Bytes(), result) != nil {
			t.Fatalf("%s: %d %.250s", path, w.Code, w.Body.Bytes())
		}
	}
	req("history?ref=HEAD", 400, nil)
	req("review?history=HEAD", 400, nil)
	req("review?history="+revision, 409, nil)
	var history localreview.History
	req("history", 200, &history)
	if history.Head != last || history.Compared != 4 || history.Incomplete != 0 || history.Truncated || len(history.Entries) != 3 {
		t.Fatalf("history: %+v", history)
	}
	a, b, c := history.Entries[0], history.Entries[1], history.Entries[2]
	if a.Head != last || a.Base != addition || a.Breaking == 0 || b.Base != unrelated || b.Contracts != 1 || c.Head != revision || c.Base != first || c.Groups != 1 || !strings.Contains(c.Summary, "term") || c.At.IsZero() {
		t.Fatalf("wrong pairs: %+v", history)
	}
	req("review?history="+unlisted, 409, nil)
	req("review?history="+unrelated, 409, nil)
	req("review?history="+first, 409, nil)
	req("review?history="+revision+"&routes=true&base=HEAD", 400, nil)
	var r localreview.Report
	req("review?history="+revision+"&routes=true", 200, &r)
	if r.HeadCommit != revision || r.BaseCommit != first || r.RouteScan == nil || r.WireScan == nil || len(r.WireScan.Groups) != 1 || r.WireScan.Groups[0].Example == nil {
		t.Fatalf("wrong review: %+v", r)
	}
	var originalReview localreview.Report
	req("review", 200, &originalReview)
	if originalReview.HeadCommit != last || originalReview.BaseCommit != addition || originalReview.Breaking == 0 || originalReview.WireScan != nil {
		t.Fatalf("original review lost: %+v", originalReview)
	}
	if p.git("status", "--porcelain") != before {
		t.Fatal("checkout modified")
	}
}
