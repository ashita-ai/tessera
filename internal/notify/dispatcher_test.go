package notify_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/notify"
)

func TestWebhookSignAndSSRFGuard(t *testing.T) {
	sig := notify.SignPayload([]byte(`{"hello":"world"}`), "secret")
	if len(sig) != 64 {
		t.Fatalf("expected 64-char sha256 hex, got %q", sig)
	}

	slack := notify.FormatSlackPayload(notify.Event{
		Type:    "changeset.created",
		Service: "orders-api",
		Summary: "Breaking change proposed",
	})
	if !strings.Contains(slack["text"].(string), "orders-api") {
		t.Fatalf("unexpected slack text: %+v", slack)
	}

	// SSRF guard must reject localhost when allowPrivate=false
	disp := notify.NewDispatcher(nil, "", nil, false)
	err := disp.Deliver(context.Background(), domain.WebhookConfig{
		URL: "http://127.0.0.1:9999/hook",
	}, notify.Event{Type: "test", Summary: "hi"})
	if err == nil || !strings.Contains(err.Error(), "blocked private IP") {
		t.Fatalf("expected SSRF private IP rejection, got %v", err)
	}
}
