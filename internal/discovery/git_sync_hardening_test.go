package discovery

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestScrubCredentials(t *testing.T) {
	raw := "fatal: repository 'https://alice:ghp_secret_token123@github.com/org/repo.git/' not found\nand http://token@internal.local/x.git"
	got := scrubCredentials(raw)
	if strings.Contains(got, "ghp_secret_token123") || strings.Contains(got, "alice:") || strings.Contains(got, "token@") {
		t.Fatalf("credentials leaked in scrubbed output: %q", got)
	}
	if !strings.Contains(got, "https://***@github.com/org/repo.git/") {
		t.Fatalf("expected scrubbed https URL, got %q", got)
	}
	if !strings.Contains(got, "http://***@internal.local/x.git") {
		t.Fatalf("expected scrubbed http URL, got %q", got)
	}
}

func TestRepoPollerStopDrainsCleanly(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	coord := coordinator.New(st, engine.NewRegistry(), nil, false)
	syncer := NewGitSyncer(st, coord, t.TempDir(), logger)
	poller := NewRepoPoller(st, syncer, 5*time.Millisecond, logger)
	poller.Start(ctx)

	time.Sleep(15 * time.Millisecond)
	cancel()

	done := make(chan struct{})
	go func() {
		poller.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RepoPoller.Stop did not return after context cancellation")
	}
}
