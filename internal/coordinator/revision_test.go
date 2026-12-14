package coordinator_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/google/uuid"
)

func TestReviewPreservesSubmittedRevision(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer, caller, late := impactService(t, st), impactService(t, st), impactService(t, st)
			initial, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			depend := func(id string) {
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: id, ProducerServiceID: producer, OperationKey: "GET /orders/{id}"}))
			}
			depend(caller)
			edit := submission(producer, ordersHTTPv2BreakCurrency)
			edit.SourceRef = "PR#33"
			edit.CommitSHA = strings.ReplaceAll(uuid.NewString(), "-", "") + "abc12345"
			edit.Interfaces[0].InterfaceName = "  public "
			duplicate := edit
			duplicate.Interfaces = append([]coordinator.InterfaceSubmission{edit.Interfaces[0]}, submission(producer, ordersHTTPv1).Interfaces...)
			if _, err = c.Check(ctx, duplicate); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatalf("duplicate normalized names: %v", err)
			}
			out, err := c.Publish(ctx, edit)
			requireOK(t, err)
			if out.ChangeSet == nil || out.ChangeSet.Changes[0].InterfaceID != initial.Contracts[0].InterfaceID {
				t.Fatal("whitespace created a new interface")
			}
			retry, err := c.Publish(ctx, edit)
			requireOK(t, err)
			if retry.Action != "proposal_existing" || retry.ChangeSet.CommitSHA != edit.CommitSHA {
				t.Fatal("lost commit on retry")
			}
			page, err := st.ListChangeSets(ctx, store.ChangeSetFilter{ServiceID: producer, Query: edit.CommitSHA[:12]})
			requireOK(t, err)
			if len(page) != 1 || page[0].ID != out.ChangeSet.ID || page[0].CommitSHA != edit.CommitSHA {
				t.Fatal("cannot look up revision")
			}
			depend(late)
			fresh, err := c.RefreshChangeSet(ctx, out.ChangeSet.ID, "reviewer")
			requireOK(t, err)
			stored, err := st.GetChangeSet(ctx, fresh.ID)
			requireOK(t, err)
			if stored.CommitSHA != edit.CommitSHA || stored.SourceRef != edit.SourceRef {
				t.Fatal("lost revision during impact refresh")
			}
			_, _, err = c.Acknowledge(ctx, fresh.ID, caller, domain.AckApproved, "reviewer", "ok", nil)
			requireOK(t, err)
			_, contracts, err := c.Acknowledge(ctx, fresh.ID, late, domain.AckApproved, "reviewer", "ok", nil)
			requireOK(t, err)
			if len(contracts) != 1 || contracts[0].CommitSHA != edit.CommitSHA {
				t.Fatalf("incorrect publication revision %+v", contracts)
			}
			for _, action := range []string{"changeset.created", "changeset.published"} {
				events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: fresh.ID, Action: action})
				requireOK(t, err)
				if len(events) != 1 || events[0].Payload["commit_sha"] != edit.CommitSHA {
					t.Fatalf("missing revision on %s: %+v", action, events)
				}
			}
		})
	}
}
