package coordinator_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestRejectVersionCollisionBeforeReview(t *testing.T) {
	for name, url := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, url)
			requireOK(t, err)
			defer st.Close()
			s := domain.Service{Name: uuid.NewString()}
			requireOK(t, st.CreateService(ctx, &s))
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			initial := submission(s.ID, ordersHTTPv1)
			_, err = c.Publish(ctx, initial)
			requireOK(t, err)
			edit := submission(s.ID, ordersHTTPv2BreakCurrency)
			reject := func(version string) {
				t.Helper()
				edit.CheckToken = ""
				edit.Interfaces[0].Version = version
				check, err := c.Check(ctx, edit)
				var problem *domain.AppError
				if check != nil || !errors.As(err, &problem) || problem.Code != "CONTRACT_VERSION_EXISTS" || !strings.Contains(problem.Message, version) || !strings.Contains(problem.Message, "public") {
					t.Fatalf("unexpected check: %+v %v", check, err)
				}
				if _, err := c.Publish(ctx, edit); !errors.As(err, &problem) || problem.Code != "CONTRACT_VERSION_EXISTS" {
					t.Fatalf("opened a review for a used version: %v", err)
				}
			}
			reject("1.0.0")
			initial.Interfaces[0].Version = "1.0.0"
			noop, err := c.Publish(ctx, initial)
			requireOK(t, err)
			if noop.Action != "no_change" {
				t.Fatalf("unexpected retry %+v", noop)
			}
			edit.Interfaces[0].Version = "2.0.0"
			checked, err := c.Check(ctx, edit)
			requireOK(t, err)
			// A compatible edit claims that version before publication.
			sibling := submission(s.ID, strings.Replace(ordersHTTPv1, "amount:\n", "note: {type: string}\n                  amount:\n", 1))
			sibling.Interfaces[0].Version = "2.0.0"
			_, err = c.Publish(ctx, sibling)
			requireOK(t, err)
			edit.CheckToken = checked.CheckToken
			_, err = c.Publish(ctx, edit)
			requireStaleCheck(t, err)
			reject("1.0.0")
			reject("2.0.0")
			reviews, err := st.ListChangeSets(ctx, store.ChangeSetFilter{ServiceID: s.ID})
			requireOK(t, err)
			if len(reviews) != 0 {
				t.Fatalf("unexpected reviews %+v", reviews)
			}
			edit.Interfaces[0].Version = "3.0.0"
			result, err := c.Publish(ctx, edit)
			requireOK(t, err)
			if result.ChangeSet == nil {
				t.Fatal("expected pending review for unused version")
			}
		})
	}
}
