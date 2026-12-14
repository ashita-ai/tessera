package coordinator_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

// Earlier engines considered widening a response integer wire-compatible.
// Keep the rest of the actual engine, including the removed-method finding.
type priorGRPCEngine struct{ engine.ContractEngine }

func (e priorGRPCEngine) Diff(old, next string, mode domain.CompatibilityMode) (*domain.DiffResult, error) {
	diff, err := e.ContractEngine.Diff(old, next, mode)
	if err != nil {
		return nil, err
	}
	changes := slices.DeleteFunc(diff.Changes, func(ch domain.DiffChange) bool {
		return ch.Code == "GRPC_FIELD_INTEGER_WIDENED"
	})
	return engine.FinalizeDiff(e.Protocol(), mode, changes), nil
}

func requireReviewConflict(t *testing.T, err error, code string) {
	t.Helper()
	var problem *domain.AppError
	if !errors.Is(err, domain.ErrConflict) || !errors.As(err, &problem) || problem.Code != code {
		t.Fatalf("expected %s, got %v", code, err)
	}
}

func TestReviewRechecksEngineAfterUpgrade(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			service := func() string {
				id := uuid.NewString()
				requireOK(t, st.CreateService(ctx, &domain.Service{ID: id, Name: id}))
				return id
			}
			producer, first, second, reader := service(), service(), service(), service()
			old := coordinator.New(st, engine.NewRegistry(priorGRPCEngine{grpcengine.New()}), nil, false)
			const spec = `syntax="proto3"; package shop;
message Empty {}
message Price { int32 cents = 1; }
service Prices {
  rpc Read(Empty) returns (Price);
  rpc Retire(Empty) returns (Empty);
}`
			in := coordinator.PublishInput{ServiceID: producer, Interfaces: []coordinator.InterfaceSubmission{{
				InterfaceName: "rpc", Protocol: domain.ProtocolGRPC, RawSpec: spec,
			}}}
			initial, err := old.Publish(ctx, in)
			requireOK(t, err)
			for consumer, method := range map[string]string{first: "Retire", second: "Retire", reader: "Read"} {
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
					ProducerServiceID: producer, ConsumerServiceID: consumer, OperationKey: "shop.Prices/" + method,
				}))
			}
			in.Interfaces[0].RawSpec = strings.Replace(strings.Replace(spec, "int32", "int64", 1), "rpc Retire(Empty) returns (Empty);", "", 1)
			in.Interfaces[0].Version = "3.0.0"
			proposal, err := old.Publish(ctx, in)
			requireOK(t, err)
			if proposal.ChangeSet == nil || len(proposal.AffectedServices) != 2 {
				t.Fatalf("expected only the retired method's two callers: %+v", proposal)
			}
			id := proposal.ChangeSet.ID
			_, _, err = old.Acknowledge(ctx, id, first, domain.AckApproved, "first", "retired", nil)
			requireOK(t, err)

			// Start the current engine on the persisted review.
			c := coordinator.New(st, engine.NewRegistry(grpcengine.New()), nil, false)
			review, err := c.GetReview(ctx, id)
			requireOK(t, err)
			if review.Conflict == nil || review.Conflict.Code != "CHANGESET_IMPACT_CHANGED" ||
				!strings.Contains(review.Conflict.Message, "rpc") || len(review.Conflict.Details) != 1 ||
				review.Conflict.Details[0].Kind != "added" || review.Conflict.Details[0].Name != reader {
				t.Fatalf("missing new work: %+v", review.Conflict)
			}
			_, _, err = c.Acknowledge(ctx, id, second, domain.AckApproved, "second", "", nil)
			requireReviewConflict(t, err, "CHANGESET_IMPACT_CHANGED")
			_, _, err = c.ForcePublishChangeSet(ctx, id, "owner", "emergency")
			requireReviewConflict(t, err, "CHANGESET_IMPACT_CHANGED")
			events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id})
			requireOK(t, err)
			if len(events) != 2 {
				t.Fatalf("unexpected transition after rejected decisions: %+v", events)
			}

			replacement, err := c.RefreshChangeSet(ctx, id, "owner")
			requireOK(t, err)
			active, err := st.GetActiveContract(ctx, initial.Contracts[0].InterfaceID)
			requireOK(t, err)
			if active.ID != initial.Contracts[0].ID || replacement.ID == id || replacement.Status != domain.ChangeSetPending {
				t.Fatal("refresh must replace the review without publishing")
			}
			history, err := c.GetReview(ctx, id)
			requireOK(t, err)
			if history.ChangeSet.Status != domain.ChangeSetWithdrawn || len(history.ChangeSet.AffectedServices) != 2 ||
				history.ChangeSet.Changes[0].Diff.BreakingCount != 1 || len(history.Acknowledgments) != 1 {
				t.Fatalf("lost old review history: %+v", history)
			}
			fresh, err := c.GetReview(ctx, replacement.ID)
			requireOK(t, err)
			if fresh.Conflict != nil || len(fresh.Acknowledgments) != 0 || len(fresh.ChangeSet.AffectedServices) != 3 ||
				fresh.ChangeSet.Changes[0].Diff.BreakingCount != 2 {
				t.Fatalf("missing refreshed scope: %+v", fresh)
			}
			for _, svc := range fresh.ChangeSet.AffectedServices {
				if svc.ServiceID == reader && (len(svc.MigrationSteps) != 1 || svc.MigrationSteps[0].Code != "GRPC_FIELD_INTEGER_WIDENED" ||
					svc.MigrationSteps[0].FieldPath != "cents" || !strings.Contains(svc.MigrationSteps[0].Action, "64-bit")) {
					t.Fatalf("missing reader migration: %+v", svc)
				}
			}
			for _, consumer := range []string{second, first, reader} {
				cs, contracts, err := c.Acknowledge(ctx, replacement.ID, consumer, domain.AckApproved, "operator", "verified", nil)
				requireOK(t, err)
				if consumer != reader {
					if cs.Status != domain.ChangeSetPending || len(contracts) != 0 {
						t.Fatal("published before all new approvals")
					}
				} else if cs.Status != domain.ChangeSetPublished || len(contracts) != 1 ||
					contracts[0].Version != "3.0.0" || contracts[0].RawSpec != in.Interfaces[0].RawSpec {
					t.Fatalf("expected the reviewed draft and version, got %+v", contracts)
				}
			}
		})
	}
}

func TestReviewRechecksBreakingFindingsWithoutCallers(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	requireOK(t, st.CreateService(ctx, &domain.Service{ID: "orders", Name: "orders"}))
	c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
	_, err = c.Publish(ctx, submission("orders", ordersHTTPv1))
	requireOK(t, err)
	input := submission("orders", ordersHTTPv2BreakCurrency)
	proposal, err := c.Publish(ctx, input)
	requireOK(t, err)
	cs := proposal.ChangeSet
	diff := &cs.Changes[0].Diff
	diff.Changes[0].Message = "Older wording"
	diff.Changes[0].Suggestion = ""
	diff.Changes = append(diff.Changes, domain.DiffChange{Severity: domain.SeverityWarning, Code: "OLD_WARNING"})
	slices.Reverse(diff.Changes)
	requireOK(t, st.UpdateChangeSet(ctx, cs))
	retry, err := c.Publish(ctx, input)
	requireOK(t, err)
	if retry.Action != "proposal_existing" || retry.ChangeSet.ID != cs.ID {
		t.Fatal("wording or warning invalidated the review")
	}
	review, err := c.GetReview(ctx, cs.ID)
	requireOK(t, err)
	if review.Conflict != nil {
		t.Fatal(review.Conflict)
	}
	// The same operation was previously reported at a different field.
	diff.Changes[1].FieldPath = "amount"
	requireOK(t, st.UpdateChangeSet(ctx, cs))
	_, _, err = c.ForcePublishChangeSet(ctx, cs.ID, "owner", "reviewed independently")
	requireReviewConflict(t, err, "CHANGESET_IMPACT_CHANGED")
	next, err := c.RefreshChangeSet(ctx, cs.ID, "owner")
	requireOK(t, err)
	if next.ID == cs.ID || len(next.AffectedServices) != 0 || next.Changes[0].Diff.Changes[0].FieldPath != "currency" {
		t.Fatalf("refresh deduplicated against outdated work: %+v", next)
	}
	_, contracts, err := c.ForcePublishChangeSet(ctx, next.ID, "owner", "reviewed independently")
	requireOK(t, err)
	if len(contracts) != 1 {
		t.Fatal("current review should support an audited override")
	}
}

func TestInvalidStoredDraftCanBeWithdrawn(t *testing.T) {
	ctx := t.Context()
	st, c, cs := legacyMixedReview(t)
	cs.Changes[0].RawSpec = "openapi: ["
	requireOK(t, st.UpdateChangeSet(ctx, cs))
	review, err := c.GetReview(ctx, cs.ID)
	requireOK(t, err)
	if review.Conflict == nil || review.Conflict.Code != "CHANGESET_INVALID" || !strings.Contains(review.Conflict.Message, "public") {
		t.Fatalf("missing validation guidance: %+v", review.Conflict)
	}
	_, _, err = c.Acknowledge(ctx, cs.ID, "caller", domain.AckApproved, "consumer", "", nil)
	requireReviewConflict(t, err, "CHANGESET_INVALID")
	_, _, err = c.ForcePublishChangeSet(ctx, cs.ID, "owner", "verified")
	requireReviewConflict(t, err, "CHANGESET_INVALID")
	_, err = c.RefreshChangeSet(ctx, cs.ID, "owner")
	requireReviewConflict(t, err, "CHANGESET_INVALID")
	_, err = c.WithdrawChangeSet(ctx, cs.ID, "owner")
	requireOK(t, err)
}
