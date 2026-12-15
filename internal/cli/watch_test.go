package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/notify"
)

const sampleWatches = `{"version":1,"watches":[
 {"service":"catalog","operation":"GET /books/{id}","mode":"breaking","spec_path":"services/catalog/openapi.yaml","destination":"book-team"},
 {"service":"catalog","operation":"GET /bookmarks","mode":"any","spec_path":"services/catalog/openapi.yaml","destination":"book-team"}
]}`

func TestWatchCLIUsesTrustedRules(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/openapi.yaml", callerSpec)
	p.write("services/reader/api.ts", "fetch('/books/42')\nfetch('/bookmarks')\n")
	p.write(watchFilename, sampleWatches)
	base := p.save()
	p.write("services/catalog/openapi.yaml", strings.Replace(callerSpec, "    get: {}\n", "", 1))
	p.write(watchFilename, "untrusted replacement")
	head := p.save()
	output, err := runCLI(t, "watch", p.dir, "--baseline-rules", "--head", head)
	if err != nil {
		t.Fatalf("%s: %v", output, err)
	}
	var preview watchPreview
	if err := json.Unmarshal([]byte(output), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.BaseCommit != base || preview.HeadCommit != head || len(preview.Results) != 2 || len(preview.Notifications) != 1 {
		t.Fatalf("wrong comparison: %s", output)
	}
	checkWatch(t, preview.Results[0], "changed")
	checkWatch(t, preview.Results[1], "unchanged")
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
	p.write(watchFilename, strings.ReplaceAll(sampleWatches, `"catalog"`, `"unrelated"`))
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

func TestWatchFileValidation(t *testing.T) {
	for _, input := range []string{
		sampleWatches + "{}", strings.Repeat(" ", maxWatchBytes) + sampleWatches,
		strings.Replace(sampleWatches, "GET /bookmarks", "GET /books/{id}", 1),
		strings.Replace(sampleWatches, "GET /bookmarks", "*", 1),
		strings.Replace(sampleWatches, "book-team", "https://hidden", 1),
		strings.Replace(sampleWatches, "breaking", "source", 1),
		strings.Replace(sampleWatches, "services/", "../", 1),
		strings.Replace(sampleWatches, `"version"`, `"hidden":true,"version"`, 1),
	} {
		if _, err := decodeWatches(strings.NewReader(input)); err == nil || strings.Contains(err.Error(), "hidden") {
			t.Fatalf("unexpected validation: %v", err)
		}
	}
}

func TestWatchAlertDelivery(t *testing.T) {
	p := watchPreview{BaseCommit: "abcdef"}
	for i := 0; i < 50; i++ {
		p.Results = append(p.Results, watchResult{Status: "changed", Watch: operationWatch{Destination: "a-team", Service: "portal", Operation: "GET /" + strings.Repeat("a", 80)}, Reasons: []string{"REMOVED\n<!channel>"}})
	}
	p.Results = append(p.Results, watchResult{Status: "changed", Watch: operationWatch{Destination: "b", Service: "other", Operation: "GET /private"}})
	alerts := watchMessages(p)
	if len(alerts) != 2 || len(alerts[0].Text) > 3000 || !strings.Contains(alerts[0].Text, "more in the watch report") || strings.Contains(alerts[0].Text, "private") || strings.Contains(alerts[0].Text, "\n<!channel>") {
		t.Fatal(alerts)
	}
	payload := notify.FormatSlackPayload(notify.Event{Type: "operation.changed", Summary: alerts[0].Text})
	data, _ := json.Marshal(payload)
	if !strings.Contains(string(data), `"type":"plain_text"`) || strings.Contains(payload["text"].(string), "channel") {
		t.Fatalf("unsafe Slack block: %s", data)
	}
	const hook = "https://hooks.slack.com/services/test/test/"
	keys := map[string]string{"TESSERA_SLACK_A_TEAM": hook + "a", "TESSERA_SLACK_B": "https://example.invalid/services/test/test/b"}
	lookup := func(key string) (string, bool) { v, ok := keys[key]; return v, ok }
	var sent []string
	send := func(_ context.Context, url, body string) error {
		sent = append(sent, url)
		if url == hook+"a" {
			return errors.New("secret " + url)
		}
		if body != alerts[1].Text {
			t.Fatal("wrong recipient")
		}
		return nil
	}
	if err := sendWatchAlerts(t.Context(), alerts, lookup, send); err == nil || len(sent) != 0 {
		t.Fatal("expected preflight failure")
	}
	keys["TESSERA_SLACK_B"] = hook + "b"
	err := sendWatchAlerts(t.Context(), alerts, lookup, send)
	if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), hook) || !slices.Equal(sent, []string{hook + "a", hook + "b"}) || alerts[0].Delivered || !alerts[1].Delivered {
		t.Fatalf("delivery result %v %v", err, sent)
	}
}

func TestWatchMessageSeparatesEvidenceFromAdvice(t *testing.T) {
	for reason, want := range map[string]string{
		"REGISTRATION_MISSING at routes.py:8":                            "HTTP registration disappeared. Check the caller before deploying. · routes.py:8",
		"RESPONSE_FIELD_ADDED title at catalog.yaml":                     "Response field added · title at catalog.yaml",
		"POSSIBLE_JSON_RENAMED in response decoder cost at client.go:17": "Possible JSON field rename · response decoder cost at client.go:17",
		"REGISTRATION_FILE_EDITED at router.go":                          "Registration file edited. This may be unrelated to the operation. · router.go",
	} {
		if got := alertReason(reason); got != want {
			t.Fatalf("%q: got %q, want %q", reason, got, want)
		}
	}
}
