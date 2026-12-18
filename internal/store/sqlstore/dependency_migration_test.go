package sqlstore

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestScopedDependencyUpgrade(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://" + filepath.Join(t.TempDir(), "upgrade.db")}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		databases["postgres"] = testPostgresSchema(t, raw)
	}
	for name, dsn := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			old, err := Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer old.Close()
			a, b := &domain.Service{Name: "consumer"}, &domain.Service{Name: "producer"}
			for _, service := range []*domain.Service{a, b} {
				if err := old.CreateService(ctx, service); err != nil {
					t.Fatal(err)
				}
			}
			jsonType := "TEXT"
			if name == "postgres" {
				jsonType = "JSONB"
				if _, err := old.pool.ExecContext(ctx, "DELETE FROM tessera_migrations"); err != nil {
					t.Fatal(err)
				}
			}
			// Recreate the previous constraint, including PostgreSQL's
			// automatically shortened name, without changing global DDL.
			legacy := strings.Replace(dependencyTable, "operation_key, source, interface_id)", "operation_key, source)", 1)
			legacy = strings.Replace(legacy, "last_linked_at TEXT,", "", 1)
			legacy = strings.Replace(legacy, "linked_server_spans BIGINT NOT NULL DEFAULT 0,", "", 1)
			for _, q := range []string{
				"DROP TABLE static_dependency_origins",
				"DROP TABLE service_dependencies",
				strings.ReplaceAll(legacy, "{{JSON}}", jsonType), dependencyOriginsTable,
			} {
				if _, err := old.pool.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			at := time.Date(2023, 3, 2, 12, 1, 15, 0, time.UTC)
			for _, kind := range []string{"declared", "static", "otlp"} {
				_, err := old.pool.ExecContext(ctx, old.rebind(`INSERT INTO service_dependencies
					(id, consumer_service_id, producer_service_id, interface_id, operation_key, source,
					 used_fields, call_count, first_seen_at, last_seen_at, created_at, updated_at)
					VALUES (?, ?, ?, 'public', 'GET /items', ?, '["id"]', 17, ?, ?, ?, ?)`),
					kind, a.ID, b.ID, kind, formatTime(at), formatTime(at), formatTime(at), formatTime(at))
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := old.pool.ExecContext(ctx, `INSERT INTO static_dependency_origins
				(dependency_id,origin,namespace,call_site,confidence) VALUES
				('static','repo','','app.go:4',0.9),('static','cluster','retail','env:ORDERS_URL',0.8)`); err != nil {
				t.Fatal(err)
			}
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			checkConcurrentOpen(t, dsn)
			st, err := Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			list := func() []domain.ServiceDependency {
				t.Helper()
				rows, err := st.ListDependencies(ctx, a.ID, b.ID)
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}
			rows := list()
			if len(rows) != 3 {
				t.Fatalf("lost dependency: %+v", rows)
			}
			for _, row := range rows {
				if row.ID != string(row.Source) || row.InterfaceID != "public" || row.CallCount != 17 || row.LinkedServerSpans != 0 || row.LastLinkedAt != nil || !row.UpdatedAt.Equal(at) || !slices.Equal(row.UsedFields, []string{"id"}) {
					t.Fatalf("changed legacy row: %+v", row)
				}
			}
			checkOrigins := func(want int) {
				t.Helper()
				var count int
				if err := st.pool.QueryRowContext(ctx, "SELECT count(*) FROM static_dependency_origins WHERE dependency_id = 'static'").Scan(&count); err != nil || count != want {
					t.Fatalf("origins = %d want %d (%v)", count, want, err)
				}
			}
			checkOrigins(2)
			dep := domain.ServiceDependency{ConsumerServiceID: a.ID, ProducerServiceID: b.ID, OperationKey: "GET /items", UsedFields: []string{"total"}, InterfaceID: "private"}
			if err := st.SaveDeclaration(ctx, &dep, at); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("edit targeted wrong interface: %v", err)
			}
			if err := st.SaveDeclaration(ctx, &dep, time.Time{}); err != nil {
				t.Fatal(err)
			}
			if dep.ID == "declared" || len(list()) != 4 {
				t.Fatal("new scope overwrote original")
			}
			edit := dep
			edit.UsedFields = []string{"description"}
			if err := st.SaveDeclaration(ctx, &edit, dep.UpdatedAt); err != nil {
				t.Fatal(err)
			}
			if edit.ID != dep.ID || edit.InterfaceID != "private" {
				t.Fatal("lost scope on update")
			}
			broad := domain.ServiceDependency{ConsumerServiceID: a.ID, ProducerServiceID: b.ID, OperationKey: dep.OperationKey}
			if err := st.UpsertDependency(ctx, &broad); err != nil {
				t.Fatal(err)
			}
			if len(list()) != 5 {
				t.Fatal("unscoped update changed scoped declaration")
			}
			if err := st.DeleteDependency(ctx, "static"); err != nil {
				t.Fatal(err)
			}
			checkOrigins(0)
			if len(list()) != 4 {
				t.Fatal("deletion removed an unrelated scope")
			}
		})
	}
}
