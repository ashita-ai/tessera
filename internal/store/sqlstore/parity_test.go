package sqlstore

import (
	"errors"
	"os"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func TestDialectParityServiceTxAndPagination(t *testing.T) {
	dbs := map[string]string{"sqlite": "sqlite://:memory:"}
	if dsn := os.Getenv("TESSERA_TEST_POSTGRES"); dsn != "" {
		dbs["postgres"] = testPostgresSchema(t, dsn)
	}
	for name, dsn := range dbs {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			// WithServiceTx must return ErrNotFound for a nonexistent service on both dialects.
			called := false
			err = st.WithServiceTx(ctx, "missing-service-id", func(store.Store) error {
				called = true
				return nil
			})
			if !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("expected ErrNotFound for missing service, got %v", err)
			}
			if called {
				t.Fatalf("expected transaction callback not to run for missing service")
			}

			// Negative offsets and oversized limits must be clamped safely on both dialects.
			if _, err := st.ListServices(ctx, store.ServiceFilter{Limit: 1000000, Offset: -10}); err != nil {
				t.Fatalf("ListServices negative offset/large limit failed: %v", err)
			}
			if _, err := st.ListChangeSets(ctx, store.ChangeSetFilter{Limit: 1000000, Offset: -10}); err != nil {
				t.Fatalf("ListChangeSets negative offset/large limit failed: %v", err)
			}
			if _, err := st.ListAuditEvents(ctx, store.AuditFilter{Limit: 1000000, Offset: -10}); err != nil {
				t.Fatalf("ListAuditEvents negative offset/large limit failed: %v", err)
			}
		})
	}
}

func TestWithSQLitePragmas(t *testing.T) {
	if got := withSQLitePragmas(":memory:"); got != ":memory:" {
		t.Fatalf("expected :memory: unchanged, got %q", got)
	}
	if got := withSQLitePragmas("./tessera.db"); got != "./tessera.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)" {
		t.Fatalf("unexpected pragma DSN: %q", got)
	}
	if got := withSQLitePragmas("./tessera.db?cache=shared"); got != "./tessera.db?cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)" {
		t.Fatalf("unexpected pragma DSN with existing query: %q", got)
	}
}
