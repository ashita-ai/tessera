package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

const (
	DialectSQLite   = "sqlite"
	DialectPostgres = "postgres"
)

// Both *sql.DB and *sql.Tx run the same store queries.
type executor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// SQLStore implements store.Store on top of database/sql for both SQLite and PostgreSQL.
type SQLStore struct {
	db       executor
	pool     *sql.DB
	dialect  string
	snapshot bool
}

// Open connects to SQLite or PostgreSQL based on databaseURL and applies schema migrations.
func Open(ctx context.Context, databaseURL string) (*SQLStore, error) {
	url := strings.TrimSpace(databaseURL)
	if url == "" {
		url = "sqlite://./tessera.db"
	}

	var driver, dsn, dialect string
	switch {
	case strings.HasPrefix(url, "postgres://"), strings.HasPrefix(url, "postgresql://"):
		driver = "pgx"
		dsn = url
		dialect = DialectPostgres
	case strings.HasPrefix(url, "sqlite://"):
		driver = "sqlite"
		dsn = withSQLitePragmas(strings.TrimPrefix(url, "sqlite://"))
		dialect = DialectSQLite
	default:
		driver = "sqlite"
		dsn = withSQLitePragmas(url)
		dialect = DialectSQLite
	}

	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s database: %w", dialect, err)
	}

	if dialect == DialectSQLite {
		// Single connection for in-memory SQLite keeps the ephemeral DB alive across goroutines;
		// for file-backed SQLite, WAL + single writer pool prevents SQLITE_BUSY under load.
		db.SetMaxOpenConns(1)
		if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000;`); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("configure sqlite pragmas: %w", err)
		}
		if dsn != ":memory:" && !strings.Contains(dsn, "mode=memory") {
			_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = WAL;`)
		}
	} else {
		db.SetMaxOpenConns(25)
		db.SetMaxIdleConns(5)
		db.SetConnMaxLifetime(30 * time.Minute)
	}

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping %s database: %w", dialect, err)
	}

	s := &SQLStore{db: db, pool: db, dialect: dialect}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate %s database: %w", dialect, err)
	}
	return s, nil
}

// withSQLitePragmas appends foreign_keys and busy_timeout query pragmas to
// file-backed SQLite DSNs so they remain active even if database/sql opens a
// fresh connection after an error.
func withSQLitePragmas(dsn string) string {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" || trimmed == ":memory:" || strings.Contains(trimmed, "mode=memory") || strings.Contains(trimmed, "_pragma=") {
		return trimmed
	}
	sep := "?"
	if strings.Contains(trimmed, "?") {
		sep = "&"
	}
	return trimmed + sep + "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
}

// WithSnapshot avoids combining an old pending status with a newer approval
// or active version. SQLite pins the WAL snapshot at the first read. Postgres
// needs repeatable read because its default snapshots each query separately.
func (s *SQLStore) WithSnapshot(ctx context.Context, fn func(store.Store) error) error {
	if s.db != s.pool {
		// A rebase runs its final check inside the producer transaction.
		return fn(s)
	}
	opts := &sql.TxOptions{ReadOnly: true}
	if s.dialect == DialectPostgres {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.pool.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	scoped := *s
	scoped.db, scoped.snapshot = tx, true
	return fn(&scoped)
}

// WithServiceTx locks the producer before reading any mutable state, including
// pending approvals. Different proposals can target the same active contract.
func (s *SQLStore) WithServiceTx(ctx context.Context, serviceID string, fn func(store.Store) error) error {
	if s.db != s.pool {
		return fmt.Errorf("cannot nest service transactions")
	}
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if s.dialect == DialectPostgres {
		var id string
		err = tx.QueryRowContext(ctx, s.rebind("SELECT id FROM services WHERE id = ? FOR UPDATE"), serviceID).Scan(&id)
		if err == sql.ErrNoRows {
			return domain.NotFound("service", serviceID)
		}
	} else {
		// Acquire the SQLite writer lock before taking a read snapshot, even
		// when multiple Tessera processes share a WAL database.
		res, execErr := tx.ExecContext(ctx, "UPDATE services SET updated_at = updated_at WHERE id = ?", serviceID)
		if execErr != nil {
			err = execErr
		} else if n, _ := res.RowsAffected(); n == 0 {
			return domain.NotFound("service", serviceID)
		}
	}
	if err != nil {
		return err
	}
	scoped := *s
	scoped.db = tx
	// A request may have waited for the producer after authentication.
	// Recheck revocation and expiry and hold the key through commit.
	if p, ok := domain.Caller(ctx); ok {
		if err := scoped.checkCredential(ctx, p); err != nil {
			return err
		}
	}
	if err := fn(&scoped); err != nil {
		return err
	}
	return tx.Commit()
}

// Close closes the underlying database connection pool.
func (s *SQLStore) Close() error {
	return s.pool.Close()
}

// Ping verifies database connectivity.
func (s *SQLStore) Ping(ctx context.Context) error {
	return s.pool.PingContext(ctx)
}

// Dialect returns "sqlite" or "postgres".
func (s *SQLStore) Dialect() string {
	return s.dialect
}

// rebind rewrites '?' placeholders into '$1, $2, ...' for PostgreSQL.
func (s *SQLStore) rebind(query string) string {
	if s.dialect != DialectPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	idx := 1
	inSingle := false
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if ch == '\'' {
			inSingle = !inSingle
			b.WriteByte(ch)
			continue
		}
		if ch == '?' && !inSingle {
			fmt.Fprintf(&b, "$%d", idx)
			idx++
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func formatTime(t time.Time) string {
	// Fixed fractional precision keeps new timestamps lexically sortable in both databases.
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func formatTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return formatTime(*t)
}

func parseTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	return time.Time{}
}

func parseNullTime(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t := parseTime(ns.String)
	if t.IsZero() {
		return nil
	}
	return &t
}

func marshalJSON(v any) string {
	if v == nil {
		return "null"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

func unmarshalJSON[T any](raw string, fallback T) T {
	if raw == "" || raw == "null" {
		return fallback
	}
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return fallback
	}
	return out
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") ||
		strings.Contains(msg, "duplicate key value") ||
		strings.Contains(msg, "sqlstate 23505")
}
