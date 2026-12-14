package sqlstore

import (
	"os"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func TestReviewParticipantBeforePagination(t *testing.T) {
	dsns := map[string]string{"sqlite": "sqlite://:memory:"}
	if url := os.Getenv("TESSERA_TEST_POSTGRES"); url != "" {
		dsns["postgres"] = testPostgresSchema(t, url)
	}
	for name, dsn := range dsns {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			st, err := Open(ctx, dsn)
			check(err)
			defer st.Close()
			provider := &domain.Service{Name: "books"}
			client := &domain.Service{Name: "reader"}
			check(st.CreateService(ctx, provider))
			check(st.CreateService(ctx, client))
			oldest := &domain.ChangeSet{ServiceID: provider.ID, Title: "remove ISBN", AffectedServices: []domain.AffectedService{{ServiceID: client.ID}}}
			check(st.CreateChangeSet(ctx, oldest))
			check(st.CreateChangeSet(ctx, &domain.ChangeSet{ServiceID: client.ID, Title: "change reader"}))
			for range 105 {
				check(st.CreateChangeSet(ctx, &domain.ChangeSet{ServiceID: provider.ID, Title: "remove ISBN", AffectedServices: []domain.AffectedService{{ServiceID: client.ID + "-other"}}}))
			}
			f := store.ChangeSetFilter{ParticipantID: client.ID, Status: domain.ChangeSetPending, Limit: 1, Offset: 1}
			page, err := st.ListChangeSets(ctx, f)
			check(err)
			if len(page) != 1 || page[0].ID != oldest.ID {
				t.Fatalf("review beyond first page was dropped: %+v", page)
			}
			f.Offset, f.Query, f.ServiceID = 0, "isbn", provider.ID
			page, err = st.ListChangeSets(ctx, f)
			check(err)
			if len(page) != 1 || page[0].ID != oldest.ID {
				t.Fatal(page)
			}
			f.Status = domain.ChangeSetPublished
			page, err = st.ListChangeSets(ctx, f)
			check(err)
			if len(page) != 0 {
				t.Fatal("status filter ignored")
			}
		})
	}
}
