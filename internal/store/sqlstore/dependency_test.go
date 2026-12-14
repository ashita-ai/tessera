package sqlstore

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func TestDependencyProjectionUpdates(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if url := os.Getenv("TESSERA_TEST_POSTGRES"); url != "" {
		databases["postgres"] = url
	}
	for name, url := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := Open(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			service := func() string {
				t.Helper()
				svc := &domain.Service{Name: uuid.NewString()}
				if err := st.CreateService(ctx, svc); err != nil {
					t.Fatal(err)
				}
				return svc.ID
			}
			consumer, producer := service(), service()
			observed := time.Unix(1700000000, 0)
			upsert := func(payload string) domain.ServiceDependency {
				t.Helper()
				dep := domain.ServiceDependency{ConsumerServiceID: consumer, ProducerServiceID: producer, LastSeenAt: observed, CallCount: 1}
				if err := json.Unmarshal([]byte(payload), &dep); err != nil {
					t.Fatal(err)
				}
				before := time.Now()
				if err := st.UpsertDependency(ctx, &dep); err != nil {
					t.Fatal(err)
				}
				if dep.ID == "" || dep.CreatedAt.IsZero() || dep.UpdatedAt.Before(before) || dep.UpdatedAt.After(time.Now()) || !dep.FirstSeenAt.Equal(observed) || !dep.LastSeenAt.Equal(observed) {
					t.Fatalf("incorrect identity or timestamps: %+v", dep)
				}
				rows, err := st.ListDependencies(ctx, consumer, producer)
				if err != nil || len(rows) != 1 || !reflect.DeepEqual(dep, rows[0]) {
					t.Fatalf("returned %+v, persisted %+v (err=%v)", dep, rows, err)
				}
				return dep
			}
			initial := upsert(`{"used_fields":["id"],"pinned_version":"1.0.0"}`)
			if !initial.CreatedAt.Equal(initial.UpdatedAt) {
				t.Fatalf("unexpected creation time: %+v", initial)
			}
			for i, tc := range []struct {
				payload string
				want    []string
			}{
				{`{}`, []string{"id"}},
				{`{"used_fields":null}`, []string{"id"}},
				{`{"used_fields":["amount","currency"]}`, []string{"amount", "currency"}},
				{`{"used_fields":[]}`, []string{}},
				{`{}`, []string{}},
			} {
				dep := upsert(tc.payload)
				if dep.ID != initial.ID || !dep.CreatedAt.Equal(initial.CreatedAt) || dep.CallCount != int64(i+2) || dep.PinnedVersion != "1.0.0" || dep.UsedFields == nil || !slices.Equal(dep.UsedFields, tc.want) {
					t.Fatalf("update %s returned %+v, want ID %q and fields %v", tc.payload, dep, initial.ID, tc.want)
				}
			}
		})
	}
}

func TestSearchBeforePagination(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if url := os.Getenv("TESSERA_TEST_POSTGRES"); url != "" {
		databases["postgres"] = url
	}
	for name, url := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := Open(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			team := &domain.Team{Name: "West Team " + uuid.NewString()}
			if err := st.CreateTeam(ctx, team); err != nil {
				t.Fatal(err)
			}
			producer := &domain.Service{Name: uuid.NewString(), OwnerTeamID: team.ID, DisplayName: "Pay!_100%"}
			if err := st.CreateService(ctx, producer); err != nil {
				t.Fatal(err)
			}
			for query, n := range map[string]int{"WEST TEAM": 1, "pay!_100%": 1, "pay!x100%": 0, "unrelated": 0} {
				svcs, err := st.ListServices(ctx, store.ServiceFilter{TeamID: team.ID, Query: query})
				if err != nil || len(svcs) != n {
					t.Fatalf("service search %q: got %d, %v", query, len(svcs), err)
				}
			}
			matched := &domain.ChangeSet{ServiceID: producer.ID, Title: "Change 50%!_",
				Changes:          []domain.InterfaceChange{{InterfaceName: "public-http", RawSpec: "irrelevant"}},
				AffectedServices: []domain.AffectedService{{ServiceName: "billing", MigrationSteps: []domain.MigrationStep{{FieldPath: "customer.email"}}}}}
			for _, cs := range []*domain.ChangeSet{matched, {ServiceID: producer.ID, Title: "Other"}} {
				if err := st.CreateChangeSet(ctx, cs); err != nil {
					t.Fatal(err)
				}
			}
			for query, want := range map[string]bool{"BILLING": true, "customer.email": true, "Public-http": true, "50%!_": true, "!_": true, "50a!b": false, "irrelevant": false, "migration_steps": false, "'": false} {
				list, err := st.ListChangeSets(ctx, store.ChangeSetFilter{Query: query, ServiceID: producer.ID, Status: domain.ChangeSetPending, Limit: 1})
				if err != nil || want && (len(list) != 1 || list[0].ID != matched.ID) || !want && len(list) != 0 {
					t.Fatalf("review search %q: %+v, %v", query, list, err)
				}
			}
		})
	}
}

func TestDeclarationCompetingEdits(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		databases["postgres"] = testPostgresSchema(t, raw)
	}
	for name, dsn := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			a, b := &domain.Service{Name: "consumer"}, &domain.Service{Name: "producer"}
			for _, svc := range []*domain.Service{a, b} {
				if err := st.CreateService(ctx, svc); err != nil {
					t.Fatal(err)
				}
			}
			initial := domain.ServiceDependency{ConsumerServiceID: a.ID, ProducerServiceID: b.ID, OperationKey: "GET /orders", UsedFields: []string{"id"}, PinnedVersion: "1.0.0"}
			if err := st.SaveDeclaration(ctx, &initial, time.Time{}); err != nil {
				t.Fatal(err)
			}
			results := make(chan error, 2)
			start := make(chan struct{})
			for _, field := range []string{"status", "total"} {
				go func() {
					<-start
					edit := domain.ServiceDependency{ConsumerServiceID: a.ID, ProducerServiceID: b.ID, OperationKey: initial.OperationKey, UsedFields: []string{field}}
					results <- st.SaveDeclaration(ctx, &edit, initial.UpdatedAt)
				}()
			}
			close(start)
			e1, e2 := <-results, <-results
			if e1 != nil {
				e1, e2 = e2, e1
			}
			if e1 != nil || !errors.Is(e2, domain.ErrConflict) {
				t.Fatalf("competing edits: %v, %v", e1, e2)
			}
			rows, err := st.ListAllDependencies(ctx)
			if err != nil || len(rows) != 1 || rows[0].ID != initial.ID || rows[0].PinnedVersion != "1.0.0" || len(rows[0].UsedFields) != 1 || rows[0].UsedFields[0] == "id" {
				t.Fatalf("lost declaration: %+v %v", rows, err)
			}
		})
	}
}
