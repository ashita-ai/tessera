package sqlstore

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Every opener must see a complete, usable schema, including when multiple
// replicas start against a new deployment at the same time.
func TestConcurrentSchemaSetup(t *testing.T) {
	ctx := t.Context()
	databases := map[string]string{"sqlite": "sqlite://" + filepath.Join(t.TempDir(), "concurrent.db")}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		db, err := sql.Open("pgx", raw)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		schema := "tessera_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
				t.Error(err)
			}
		}()
		dsn, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		q := dsn.Query()
		q.Set("search_path", schema)
		dsn.RawQuery = q.Encode()
		databases["postgres"] = dsn.String()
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
