package localreview

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExploreRejectsStaleReviewSessions(t *testing.T) {
	// Reject stale sessions before checking Git, listing history or pinning a freeze.
	p := newRangeFixture(t)
	p.write("openapi.yaml", callerSpec)
	p.save()
	project := &Project{dir: p.dir, base: "HEAD"}
	h := project.SessionHandler("current")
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
