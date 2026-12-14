package sqlstore

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Every opener must see a complete, usable schema, including when multiple
// replicas start against a new deployment at the same time.
func TestConcurrentSchemaSetup(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://" + filepath.Join(t.TempDir(), "concurrent.db")}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		databases["postgres"] = testPostgresSchema(t, raw)
	}
	for name, dsn := range databases {
		t.Run(name, func(t *testing.T) {
			checkConcurrentOpen(t, dsn)
		})
	}
}

// A fresh schema reserves a write lock on the first CREATE. On an upgrade,
// several openers can read the existing schema before any of them writes.
func TestConcurrentSQLiteUpgrade(t *testing.T) {
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "upgrade.db")
	st, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.pool.ExecContext(t.Context(), "ALTER TABLE service_dependencies DROP COLUMN call_site"); err != nil {
		t.Fatal(err)
	}
	checkConcurrentOpen(t, dsn)
	if _, err := st.ListAllDependencies(t.Context()); err != nil {
		t.Fatalf("pre-existing connection cannot read upgraded dependencies: %v", err)
	}
	checkConcurrentOpen(t, dsn)
}

func checkConcurrentOpen(t *testing.T, dsn string) {
	t.Helper()
	ctx := t.Context()
	const workers = 4
	start := make(chan struct{})
	results := make(chan error, workers)
	for range workers {
		go func() {
			<-start
			st, err := Open(ctx, dsn)
			if err == nil {
				_, err = st.ListTeams(ctx)
				st.Close()
			}
			results <- err
		}()
	}
	close(start)
	for range workers {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}

func TestSQLiteUpgradeRollsBackOnFailure(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "broken.db")
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Creating the services index must fail after creating the teams table.
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE services (id TEXT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	if st, err := Open(t.Context(), dsn); err == nil {
		st.Close()
		t.Fatal("unexpected success with malformed services table")
	}
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sqlite_master WHERE name = 'teams'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected no partial schema, got %d teams tables, error %v", count, err)
	}
	if _, err := db.ExecContext(t.Context(), "DROP TABLE services"); err != nil {
		t.Fatal(err)
	}
	st, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
}

func testPostgresSchema(t *testing.T, raw string) string {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open("pgx", raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	schema := "tessera_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	dsn, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := dsn.Query()
	q.Set("search_path", schema)
	dsn.RawQuery = q.Encode()
	return dsn.String()
}

// A rolling restart must not ask for a table lock that conflicts with writes
// on another replica. Even an ALTER TABLE ADD COLUMN IF NOT EXISTS does that.
func TestPostgresStartupDuringReview(t *testing.T) {
	raw := os.Getenv("TESSERA_TEST_POSTGRES")
	if raw == "" {
		t.Skip("requires TESSERA_TEST_POSTGRES")
	}
	dsn := testPostgresSchema(t, raw)
	first, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	review, err := first.pool.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer review.Rollback()
	if _, err = review.ExecContext(t.Context(), "LOCK TABLE services, acknowledgments IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	next, err := Open(ctx, dsn+"&lock_timeout=500ms")
	if err != nil {
		t.Fatalf("server startup blocked on live writes: %v", err)
	}
	defer next.Close()
	if _, err = next.ListTeams(ctx); err != nil {
		t.Fatal(err)
	}
}
