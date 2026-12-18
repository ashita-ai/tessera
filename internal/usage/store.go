// Package usage records opt-in, device-local stdio measurements. No service
// database, repository identifier, request body or error message belongs here.
package usage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"

	_ "modernc.org/sqlite"
)

const (
	MaxDays  = 30
	MaxCalls = 10000
)

type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open uses a dedicated per-user directory, independent of the project and
// database selected for analysis. With create=false a missing file returns
// os.ErrNotExist so inspecting usage on a fresh install writes nothing.
func Open(ctx context.Context, create bool) (*Store, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	return open(ctx, filepath.Join(base, "tessera-usage"), create)
}

func open(ctx context.Context, dir string, create bool) (*Store, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("usage directory must be absolute")
	}
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	if err := checkPrivate(dir, true); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "calls.sqlite")
	if create {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			if err := f.Close(); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	if err := checkPrivate(path, false); err != nil {
		return nil, err
	}

	name := filepath.ToSlash(path)
	if runtime.GOOS == "windows" {
		name = "/" + name
	}
	dsn := url.URL{Scheme: "file", Path: name, RawQuery: "mode=rw&_busy_timeout=250&_txlock=immediate"}
	if create {
		dsn.RawQuery += "&_synchronous=NORMAL"
	}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if create {
		// Concurrent first connections can race to change the journal mode.
		// WAL improves write throughput but the default journal works too.
		_, _ = db.ExecContext(ctx, "PRAGMA journal_mode=WAL")
		_, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS calls (
            id TEXT UNIQUE NOT NULL, day TEXT NOT NULL,
            client TEXT NOT NULL, scope TEXT NOT NULL, tool TEXT NOT NULL,
            outcome TEXT NOT NULL, gate TEXT NOT NULL, page INTEGER NOT NULL,
            milliseconds INTEGER NOT NULL, text_bytes INTEGER NOT NULL,
            rating TEXT NOT NULL DEFAULT ''
        );
        CREATE INDEX IF NOT EXISTS calls_day ON calls(day)`)
		if err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Store{db: db, now: time.Now}, nil
}

func checkPrivate(path string, dir bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if dir && !fi.IsDir() || !dir && !fi.Mode().IsRegular() || runtime.GOOS != "windows" && fi.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("expected private %s without symlinks", filepath.Base(path))
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

// Call only contains coarse labels and measurements. Validate all labels
// before storage even when a new client or tool supplies arbitrary strings.
type Call struct {
	Client       string `json:"client"`
	Scope        string `json:"scope"`
	Tool         string `json:"tool"`
	Outcome      string `json:"outcome"`
	Gate         string `json:"gate,omitempty"`
	Page         bool   `json:"later_page,omitempty"`
	Milliseconds int64  `json:"milliseconds"`
	TextBytes    int64  `json:"text_bytes"`
}

type Observer func(Call) string

func label(s, fallback string, allowed ...string) string {
	for _, a := range allowed {
		if a == s {
			return a
		}
	}
	return fallback
}

func (c *Call) normalize() {
	c.Client = label(c.Client, "other", "codex", "claude", "cursor", "antigravity")
	c.Scope = label(c.Scope, "other", "project", "workspace", "database")
	c.Tool = label(c.Tool, "other", "tessera_preflight", "tessera_context", "tessera_review", "tessera_impact", "tessera_watch", "tessera_plan", "tessera_history", "tessera_repair",
		"tessera_service_map", "tessera_preview_operation", "tessera_inspect_service", "tessera_blast_radius", "tessera_check_contract", "tessera_drift_report", "tessera_get_changeset", "tessera_release", "tessera_pending_changesets")
	c.Outcome = label(c.Outcome, "returned", "rpc_error", "tool_error", "located", "unresolved", "choose_operation", "incomplete", "needs_review", "conflict", "breaking", "no_findings", "no_matches", "matches", "changed", "unchanged")
	c.Gate = label(c.Gate, "", "pass", "fail")
}

func window(now time.Time, days int) (string, string) {
	end := now.UTC()
	return end.AddDate(0, 0, 1-days).Format(time.DateOnly), end.Format(time.DateOnly)
}

func (s *Store) Record(ctx context.Context, c Call) (string, error) {
	c.normalize()
	id := rand.Text()
	start, today := window(s.now(), MaxDays)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO calls (id,day,client,scope,tool,outcome,gate,page,milliseconds,text_bytes) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		id, today, c.Client, c.Scope, c.Tool, c.Outcome, c.Gate, c.Page, c.Milliseconds, c.TextBytes); err != nil {
		return "", err
	}
	// The table is append-only except for retention and manual deletion.
	// Holes from an out-of-order clock can only make the bound stricter.
	if _, err = tx.ExecContext(ctx, `DELETE FROM calls WHERE day < ? OR rowid <= last_insert_rowid() - ?`, start, MaxCalls); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

var ErrUnknown = errors.New("no retained call with that ID")

func (s *Store) Rate(ctx context.Context, id, rating string) error {
	if label(rating, "", "useful", "incorrect", "missed", "unclear", "clear") == "" {
		return errors.New("rating must be useful, incorrect, missed, unclear or clear")
	}
	if rating == "clear" {
		rating = ""
	}
	start, end := window(s.now(), MaxDays)
	result, err := s.db.ExecContext(ctx, "UPDATE calls SET rating=? WHERE id=? AND day BETWEEN ? AND ?", rating, id, start, end)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrUnknown
	}
	return err
}

func (s *Store) Clear(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM calls")
	return err
}
