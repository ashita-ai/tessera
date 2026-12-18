package coordinator_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestUnresolvedObservationReviewIdentity(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer, buyer := impactService(t, st), impactService(t, st)
			in := submission(producer, ordersHTTPv1)
			_, err = c.Publish(ctx, in)
			requireOK(t, err)
			observe := func(path string) string {
				t.Helper()
				d := &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: buyer, Source: domain.SourceOTLP, OperationKey: "GET /" + path + "/customer-marker", CallCount: 1}
				requireOK(t, st.UpsertDependency(ctx, d))
				return d.ID
			}
			verify := func(value any) {
				t.Helper()
				raw, err := json.Marshal(value)
				requireOK(t, err)
				if strings.Contains(string(raw), "customer-marker") {
					t.Fatal("copied an observed path into a review")
				}
			}
			observe("orders")
			id := observe("unknown")
			in.Interfaces[0].Guarantees = &domain.ServiceGuarantees{AuthScheme: "bearer"}
			in.IncludeEvidence = true
			result, err := c.Check(ctx, in)
			requireOK(t, err)
			verify(result)
			if len(result.AffectedServices) != 1 {
				t.Fatal(result.AffectedServices)
			}
			a := result.AffectedServices[0]
			if !slices.Equal(a.AffectedOperations, []string{"*", "GET /orders/{id}"}) || a.ObservedCalls != 2 || !slices.ContainsFunc(a.MigrationSteps, func(step domain.MigrationStep) bool {
				return step.UnresolvedDependencyID == id && step.NeedsUsageCheck && step.Operation == "*"
			}) {
				t.Fatalf("lost the unresolved operation or known caller: %+v", a)
			}
			created, err := c.Publish(ctx, in)
			requireOK(t, err)
			verify(created)
			if created.ChangeSet == nil {
				t.Fatal("missing proposal")
			}
			cs := created.ChangeSet.ID
			observe("unknown")
			r, err := c.GetReview(ctx, cs)
			requireOK(t, err)
			verify(r)
			if r.Conflict != nil {
				t.Fatal("repeated sample invalidated review")
			}
			requireOK(t, st.DeleteDependency(ctx, id))
			observe("replacement")
			r, err = c.GetReview(ctx, cs)
			requireOK(t, err)
			verify(r)
			if r.Conflict == nil || r.Conflict.Code != "CHANGESET_IMPACT_CHANGED" {
				t.Fatal("new unresolved dependency hijacked the previous review")
			}
			_, _, err = c.Acknowledge(ctx, cs, buyer, domain.AckApproved, "reviewer", "ok", nil)
			requireReviewConflict(t, err, "CHANGESET_IMPACT_CHANGED")
		})
	}
}
