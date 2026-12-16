package localreview

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/notify"
)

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
	p := WatchPreview{BaseCommit: "abcdef"}
	for i := 0; i < 50; i++ {
		p.Results = append(p.Results, WatchResult{Status: "changed", Watch: OperationWatch{Destination: "a-team", Service: "portal", Operation: "GET /" + strings.Repeat("a", 80)}, Reasons: []string{"REMOVED\n<!channel>"}})
	}
	p.Results = append(p.Results, WatchResult{Status: "changed", Watch: OperationWatch{Destination: "b", Service: "other", Operation: "GET /private"}})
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
