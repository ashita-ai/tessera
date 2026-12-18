package usage

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func tempStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := open(t.Context(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestRetentionAndRatings(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "usage #1 %20")
	if _, err := open(ctx, dir, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	s := tempStore(t, dir)
	now := time.Date(2026, 1, 31, 23, 0, 0, 0, time.FixedZone("west", -8*3600))
	s.now = func() time.Time { return now }
	id, err := s.Record(ctx, Call{Client: "codex", Scope: "project", Tool: "tessera_plan", Outcome: "incomplete", Gate: "pass", TextBytes: 70})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Rate(ctx, id, "arbitrary"); err == nil {
		t.Fatal("accepted freeform rating")
	}
	for _, rating := range []string{"useful", "clear", "missed", "missed"} {
		if err := s.Rate(ctx, id, rating); err != nil {
			t.Fatal(err)
		}
	}
	now = now.AddDate(0, 0, 29)
	for i := 1; i < 20; i++ {
		if _, err := s.Record(ctx, Call{Client: "claude", Scope: "database", Tool: "tessera_service_map", Outcome: "tool_error", Page: true, TextBytes: int64(i), Milliseconds: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.Report(ctx, 30, 20)
	if err != nil || r.From != "2026-02-01" || r.Total.Calls != 20 || r.Total.Errors != 19 || r.Total.Rated != 1 || r.Total.Ratings["missed"] != 1 || r.ByClient["codex"].Gates["pass"] != 1 || r.ByTool["tessera_plan"].Outcomes["incomplete"] != 1 || r.Total.P95Bytes != 19 || r.Total.P95MS != 18 || r.Total.LaterPages != 19 || r.Recent[19].ID != id || r.Recent[0].TextBytes != 19 {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = s.Report(ctx, 1, 0)
	if err != nil || r.Total.Calls != 19 || r.Total.Rated != 0 || len(r.Recent) > 0 {
		t.Fatalf("%+v %v", r, err)
	}
	now = now.AddDate(0, 0, 1)
	if err := s.Rate(ctx, id, "useful"); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	if _, err := s.Record(ctx, Call{}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM calls WHERE id=?", id).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	// Add a large batch in one transaction and check actual deletion, not
	// just the read limit.
	if _, err := s.db.Exec(`WITH RECURSIVE seq(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM seq WHERE x<?)
        INSERT INTO calls SELECT 'seed-'||x, '2026-03-03','other','other','other','returned','',0,0,0,'' FROM seq`, MaxCalls); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record(ctx, Call{}); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("SELECT count(*) FROM calls").Scan(&n); err != nil || n != MaxCalls {
		t.Fatal(n, err)
	}
	if err := s.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if r, err := s.Report(ctx, 30, 5); err != nil || r.Total.Calls != 0 {
		t.Fatal(r, err)
	}
}

func TestMultipleWritersAndPrivateLabels(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared")
	const secret = "secret-this-must-not-be-stored"
	var wg sync.WaitGroup
	for range 4 {
		s := tempStore(t, dir)
		wg.Go(func() {
			for range 10 {
				_, err := s.Record(t.Context(), Call{Tool: secret, Client: secret, Scope: secret, Outcome: secret, Gate: secret})
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	s := tempStore(t, dir)
	r, err := s.Report(t.Context(), 1, 40)
	if err != nil || r.Total.Calls != 40 || r.ByClient["other"] == nil || r.ByTool["other"] == nil || r.Total.Outcomes["returned"] != 40 || len(r.Total.Gates) != 0 {
		t.Fatal(r, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "calls.sqlite"))
	if err != nil || bytes.Contains(data, []byte(secret)) {
		t.Fatalf("unexpected file contents, err %v", err)
	}
}

func TestRejectInsecureUsagePaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	ctx := t.Context()
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(root, "link")
	if err := os.Symlink(target, symlink); err != nil {
		t.Fatal(err)
	}
	if _, err := open(ctx, symlink, true); err == nil {
		t.Fatal("followed directory symlink")
	}
	other := filepath.Join(root, "elsewhere")
	if err := os.WriteFile(other, nil, 0600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(target, "calls.sqlite")
	if err := os.Symlink(other, file); err != nil {
		t.Fatal(err)
	}
	if _, err := open(ctx, target, true); err == nil {
		t.Fatal("followed file symlink")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := open(ctx, target, true); err == nil {
		t.Fatal("accepted public directory")
	}
}
