package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

const sampleWatches = `{"version":1,"watches":[
 {"service":"catalog","operation":"GET /books/{id}","mode":"breaking","spec_path":"services/catalog/openapi.yaml","destination":"book-team"},
 {"service":"catalog","operation":"GET /bookmarks","mode":"any","spec_path":"services/catalog/openapi.yaml","destination":"book-team"}
]}`

func TestWatchCLIUsesTrustedRules(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.write("services/reader/api.ts", "fetch('/books/42')\nfetch('/bookmarks')\n")
	p.write(localreview.WatchFilename, sampleWatches)
	base := p.save()
	p.write("services/catalog/openapi.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	p.write(localreview.WatchFilename, "untrusted replacement")
	head := p.save()
	output, err := runCLI(t, "watch", p.dir, "--baseline-rules", "--head", head)
	if err != nil {
		t.Fatalf("%s: %v", output, err)
	}
	var preview localreview.WatchPreview
	if err := json.Unmarshal([]byte(output), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.BaseCommit != base || preview.HeadCommit != head || len(preview.Results) != 2 || len(preview.Notifications) != 1 {
		t.Fatalf("wrong comparison: %s", output)
	}
	if got := preview.Results[0]; got.Status != "changed" || len(got.Reasons) == 0 {
		t.Fatalf("expected changed: %+v", got)
	}
	if got := preview.Results[1]; got.Status != "unchanged" || len(got.Reasons)+len(got.Callers) > 0 {
		t.Fatalf("expected unchanged: %+v", got)
	}
	alert := preview.Notifications[0]
	if alert.Delivered || alert.Destination != "book-team" || !strings.Contains(alert.Text, "reader") || strings.Contains(alert.Text, "bookmarks") {
		t.Fatalf("wrong alert: %+v", alert)
	}
	t.Setenv("TESSERA_SLACK_BOOK_TEAM", "not-a-hook")
	out, err := runCLI(t, "watch", p.dir, "--base", base, "--head", head, "--notify")
	if err == nil || !strings.Contains(err.Error(), "TESSERA_SLACK_BOOK_TEAM") || strings.Contains(out+err.Error(), "not-a-hook") {
		t.Fatalf("expected safe hook failure: %v %s", err, out)
	}
	for _, args := range [][]string{{"--notify"}, {"--head", head, "--notify"}, {"--head="}, {"--file", "../secret"}, {"--head", head}} {
		if _, err := runCLI(t, append([]string{"watch", p.dir}, args...)...); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	p.write(localreview.WatchFilename, strings.ReplaceAll(sampleWatches, `"catalog"`, `"unrelated"`))
	out, err = runCLI(t, "watch", p.dir)
	if err == nil || !strings.Contains(out, `"status":"incomplete"`) || !strings.Contains(out, `"notifications":[]`) {
		t.Fatalf("invalid provider: %s %v", out, err)
	}
}

func TestWatchPreviewStaysInSession(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.save()
	addr := "127.0.0.1:9999"
	h := localExploreHandler(addr, http.NotFoundHandler(), []byte("{}"), localSessionHandler(p.dir, "HEAD", "", "current"))
	request := func(session, query, body, origin string, want int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://"+addr+"/api/v1/explore/watches"+query, strings.NewReader(body))
		req.Header.Set("X-Tessera-Session", session)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want || strings.Contains(rec.Body.String(), "hidden") {
			t.Fatalf("unexpected %d %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	request("wrong", "", sampleWatches, "", 409)
	request("current", "?notify=true", sampleWatches, "", 409)
	request("current", "", sampleWatches, "https://example.invalid", 403)
	request("current", "", `{"webhook":"hidden"}`, "", 400)
	if body := request("current", "", sampleWatches, "", 200); strings.Count(body, `"status":"unchanged"`) != 2 {
		t.Fatal(body)
	}
	p.write("services/catalog/openapi.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	if body := request("current", "", sampleWatches, "", 200); !strings.Contains(body, `"status":"changed"`) || strings.Contains(body, "delivered") {
		t.Fatal(body)
	}
}
