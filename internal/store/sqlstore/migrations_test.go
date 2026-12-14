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
	ctx := t.Context()
	databases := map[string]string{"sqlite": "sqlite://" + filepath.Join(t.TempDir(), "concurrent.db")}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		databases["postgres"] = testPostgresSchema(t, raw)
	}
	for name, dsn := range databases {
		t.Run(name, func(t *testing.T) {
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
		})
	}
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
