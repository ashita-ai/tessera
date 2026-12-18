package sqlstore

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func TestPendingSummaryCursor(t *testing.T) {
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
			producer := domain.Service{Name: "catalog", Environment: "qa"}
			if err := st.CreateService(ctx, &producer); err != nil {
				t.Fatal(err)
			}
			client := domain.Service{Name: "cart", Environment: "qa"}
			if err := st.CreateService(ctx, &client); err != nil {
				t.Fatal(err)
			}
			create := func(id, service, consumer string) *domain.ChangeSet {
				t.Helper()
				cs := &domain.ChangeSet{ID: id, Title: strings.Repeat("é", 140), ServiceID: service, ChangeType: domain.ChangeMajor, CommitSHA: strings.Repeat("a", 40)}
				if consumer != "" {
					cs.AffectedServices = []domain.AffectedService{{ServiceID: consumer}}
				}
				if err := st.CreateChangeSet(ctx, cs); err != nil {
					t.Fatal(err)
				}
				return cs
			}
			create("a", client.ID, "")
			create("b", producer.ID, client.ID)
			top := create("c", producer.ID, client.ID)
			create("d", producer.ID, "")
			if _, err := st.db.ExecContext(ctx, st.rebind("UPDATE changesets SET created_at=?"), formatTime(top.CreatedAt)); err != nil {
				t.Fatal(err)
			}
			f := store.PendingFilter{ServiceID: client.ID, IncludeConsumer: true, Limit: 1}
			page := func(want string) {
				t.Helper()
				p, err := st.ListPendingSummaries(ctx, f)
				if err != nil || len(p) != 1 || p[0].ID != want || p[0].Environment != "qa" || utf8.RuneCountInString(p[0].Title) != 120 || !strings.HasSuffix(p[0].Title, "…") || p[0].Commit != top.CommitSHA {
					t.Fatalf("page after %q want %s got %+v, %v", f.AfterID, want, p, err)
				}
				f.AfterID = p[0].ID
			}
			page("c")
			top.Status = domain.ChangeSetRejected
			if err := st.UpdateChangeSet(ctx, top); err != nil {
				t.Fatal(err)
			}
			create("new", client.ID, "")
			page("b")
			page("a")
			if p, err := st.ListPendingSummaries(ctx, f); err != nil || len(p) != 0 {
				t.Fatal(p, err)
			}
			f.AfterID = "d"
			if _, err := st.ListPendingSummaries(ctx, f); err == nil {
				t.Fatal("unrelated cursor")
			}
			f.AfterID = ""
			f.IncludeConsumer = false
			page("new")
			page("a")
		})
	}
}
