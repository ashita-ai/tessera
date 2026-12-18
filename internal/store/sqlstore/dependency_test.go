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

			service := func() *domain.Service {
				t.Helper()
				svc := &domain.Service{Name: uuid.NewString()}
				if err := st.CreateService(ctx, svc); err != nil {
					t.Fatal(err)
				}
				return svc
			}
			consumer, producer := service(), service()
			observed := time.Unix(1700000000, 0)
			upsert := func(payload string) domain.ServiceDependency {
				t.Helper()
				dep := domain.ServiceDependency{ConsumerServiceID: consumer.ID, ProducerServiceID: producer.ID, LastSeenAt: observed, CallCount: 1}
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
				rows, err := st.ListDependencies(ctx, consumer.ID, producer.ID)
				want := dep
				want.ConsumerServiceName, want.ProducerServiceName = consumer.Name, producer.Name
				if err != nil || len(rows) != 1 || !reflect.DeepEqual(want, rows[0]) {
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

func TestLiveDependencyEndpoints(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		databases["postgres"] = testPostgresSchema(t, raw)
	}
	for name, url := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			st, err := Open(ctx, url)
			must(err)
			defer st.Close()
			for _, id := range []string{"web", "api", "removed"} {
				must(st.CreateService(ctx, &domain.Service{ID: id, Name: id}))
			}
			for _, dep := range []domain.ServiceDependency{
				{ID: "live", ConsumerServiceID: "web", ProducerServiceID: "api"},
				{ID: "old-client", ConsumerServiceID: "removed", ProducerServiceID: "api"},
				{ID: "old-provider", ConsumerServiceID: "web", ProducerServiceID: "removed"},
				{ID: "loop", ConsumerServiceID: "api", ProducerServiceID: "api"},
				{ID: "rejected", ConsumerServiceID: "api", ProducerServiceID: "web", Status: domain.DepRejected},
			} {
				must(st.UpsertDependency(ctx, &dep))
			}
			count := func(want int) {
				t.Helper()
				stats, err := st.Stats(ctx)
				must(err)
				if int(stats.Dependencies) != want {
					t.Fatalf("stats counted %d dependencies, want %d", stats.Dependencies, want)
				}
			}
			count(4)
			must(st.DeleteService(ctx, "removed"))
			count(2)
			// The list includes rejected evidence for inspection. Dashboard totals exclude it.
			for _, tc := range []struct {
				caller, provider string
				want             []string
			}{
				{"", "", []string{"live", "loop", "rejected"}},
				{"web", "", []string{"live"}},
				{"", "api", []string{"live", "loop"}},
				{"web", "api", []string{"live"}},
				{"removed", "", nil}, {"", "removed", nil},
			} {
				rows, err := st.ListDependencies(ctx, tc.caller, tc.provider)
				must(err)
				var got []string
				for _, d := range rows {
					if d.ConsumerServiceName != d.ConsumerServiceID || d.ProducerServiceName != d.ProducerServiceID {
						t.Errorf("wrong service names on %+v", d)
					}
					got = append(got, d.ID)
				}
				slices.Sort(got)
				if !slices.Equal(got, tc.want) {
					t.Errorf("%q -> %q: got %v want %v", tc.caller, tc.provider, got, tc.want)
				}
			}
			must(st.DeleteService(ctx, "api"))
			count(0)
		})
	}
}

func TestLinkedTimeIsIndependentOfLastSeen(t *testing.T) {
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
			a, b := &domain.Service{Name: uuid.NewString()}, &domain.Service{Name: uuid.NewString()}
			for _, s := range []*domain.Service{a, b} {
				if err := st.CreateService(ctx, s); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Unix(1736000000, 51).UTC()
			dep := domain.ServiceDependency{ProducerServiceID: a.ID, ConsumerServiceID: b.ID, OperationKey: "GET /orders", Source: domain.SourceOTLP, CallCount: 1}
			add := func(seen time.Time, linked int64, stamp *time.Time) domain.ServiceDependency {
				t.Helper()
				row := dep
				row.LastSeenAt = seen
				row.LinkedServerSpans = linked
				row.LastLinkedAt = stamp
				if err := st.UpsertDependency(ctx, &row); err != nil {
					t.Fatal(err)
				}
				return row
			}
			if add(now, 1, nil).LastLinkedAt != nil {
				t.Fatal("invented timestamp")
			}
			old := now.Add(-time.Hour)
			older := old.Add(-time.Second)
			for _, row := range []domain.ServiceDependency{add(old, 1, &old), add(older, 1, &older), add(now, 0, nil), add(now, 1, nil)} {
				if row.LastLinkedAt == nil || !row.LastLinkedAt.Equal(old) || !row.LastSeenAt.Equal(now) {
					t.Fatal(row)
				}
			}
			add(now, 1, &now)
			rows, err := st.ListDependencies(ctx, b.ID, a.ID)
			if err != nil || len(rows) != 1 || rows[0].LastLinkedAt == nil || !rows[0].LastLinkedAt.Equal(now) || rows[0].LinkedServerSpans != 5 {
				t.Fatal(err, rows)
			}
			dep.LastLinkedAt = &now
			dep.LastSeenAt = now
			if st.UpsertDependency(ctx, &dep) == nil {
				t.Fatal("timestamp without link accepted")
			}
			dep.LinkedServerSpans = 1
			dep.LastSeenAt = old
			if st.UpsertDependency(ctx, &dep) == nil {
				t.Fatal("impossible time accepted")
			}
		})
	}
}
