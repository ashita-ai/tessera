package notify_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/notify"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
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

	// SSRF guard must reject loopback, CGNAT, and link-local addresses when allowPrivate=false
	disp := notify.NewDispatcher(nil, "", nil, false)
	for _, rawURL := range []string{
		"http://127.0.0.1:9999/hook",
		"http://100.64.0.1/hook",
		"http://169.254.169.254/latest/meta-data/",
	} {
		err := disp.Deliver(context.Background(), domain.WebhookConfig{
			URL: rawURL,
		}, notify.Event{Type: "test", Summary: "hi"})
		if err == nil || !strings.Contains(err.Error(), "blocked private IP") {
			t.Fatalf("expected SSRF private IP rejection for %s, got %v", rawURL, err)
		}
	}
}

func TestOnlyAffectedTeamsReceiveEvents(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	delivered := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		delivered <- r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	for _, team := range []string{"", "orders", "unrelated"} {
		if err := st.CreateWebhook(ctx, &domain.WebhookConfig{TeamID: team, URL: server.URL + "/" + team, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	disp := notify.NewDispatcher(st, "", nil, true)
	disp.Emit(ctx, notify.Event{Type: "changeset.created"}, []string{"orders"})
	seen := map[string]bool{}
	for range 2 {
		select {
		case path := <-delivered:
			seen[path] = true
		case <-time.After(3 * time.Second):
			t.Fatal("missing delivery")
		}
	}
	if !seen["/"] || !seen["/orders"] {
		t.Fatalf("unexpected targets %v", seen)
	}
	select {
	case path := <-delivered:
		t.Fatalf("unexpected additional delivery %s", path)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestWebhookRejectsRedirect(t *testing.T) {
	var followed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			followed.Store(true)
			return
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	disp := notify.NewDispatcher(nil, "", nil, true)
	err := disp.Deliver(t.Context(), domain.WebhookConfig{URL: server.URL}, notify.Event{})
	if err == nil || followed.Load() {
		t.Fatalf("redirect response %v, followed %v", err, followed.Load())
	}
}

func TestDispatcherCloseWaitsForInFlightDeliveries(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var completed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		completed.Store(true)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	if err := st.CreateWebhook(ctx, &domain.WebhookConfig{URL: server.URL, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	disp := notify.NewDispatcher(st, "", nil, true)
	disp.Emit(ctx, notify.Event{Type: "changeset.created"}, nil)
	closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := disp.Close(closeCtx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if !completed.Load() {
		t.Fatal("expected Close to wait for in-flight delivery completion")
	}
}
