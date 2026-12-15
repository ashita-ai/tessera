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

func TestRebaseChangeSet(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			reg := engine.NewRegistry(openapi.New())
			c := coordinator.New(st, reg, nil, false)
			makeService := func() string {
				s := &domain.Service{Name: uuid.NewString()}
				requireOK(t, st.CreateService(ctx, s))
				return s.ID
			}
			producer := makeService()
			first, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			ifaceID := first.Contracts[0].InterfaceID
			add := func() string {
				id := makeService()
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: id, InterfaceID: ifaceID, OperationKey: "GET /orders/{id}", UsedFields: []string{"currency"}}))
				return id
			}
			billing, web := add(), add()
			proposed := submission(producer, ordersHTTPv2BreakCurrency)
			proposed.SourceRef, proposed.CommitSHA = "PR#42", "bbaaff12"
			proposal, err := c.Publish(ctx, proposed)
			requireOK(t, err)
			id := proposal.ChangeSet.ID
			if _, err = c.PreviewRebase(ctx, id, nil); !errors.Is(err, domain.ErrConflict) {
				t.Fatal("allowed an up-to-date review")
			}
			_, _, err = c.Acknowledge(ctx, id, billing, domain.AckApproved, "billing", "done", nil)
			requireOK(t, err)
			// A documentation update ships before the second consumer responds.
			concurrent := submission(producer, strings.Replace(ordersHTTPv1, "description: OK", "description: Includes taxes", 1))
			concurrent.Interfaces[0].Guarantees = &domain.ServiceGuarantees{RateLimitRPS: new(100)}
			latest, err := c.Publish(ctx, concurrent)
			requireOK(t, err)
			if len(latest.Contracts) != 1 {
				t.Fatalf("expected active change: %s", latest.Action)
			}
			active := latest.Contracts[0]
			preview, err := c.PreviewRebase(ctx, id, nil)
			requireOK(t, err)
			if preview.Status != "ready" || preview.Token == "" || preview.Check == nil || !preview.Check.RequiresProposal {
				t.Fatalf("preview: %+v", preview)
			}
			merged := preview.Check.Changes[0]
			if !strings.Contains(merged.RawSpec, "Includes taxes") || strings.Contains(merged.RawSpec, "currency") || merged.CurrentVersion != active.Version || merged.Guarantees == nil || *merged.Guarantees.RateLimitRPS != 100 {
				t.Fatalf("incorrect merge: %+v", merged)
			}
			late := add()
			if _, err = c.RebaseChangeSet(ctx, id, preview.Token, "owner", nil); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("stale preview: %v", err)
			}
			preview, err = c.PreviewRebase(ctx, id, nil)
			requireOK(t, err)
			if len(preview.Check.AffectedServices) != 3 {
				t.Fatal("missing new caller")
			}
			unavailable := coordinator.New(failingAudit{st}, reg, nil, false)
			if _, err := unavailable.RebaseChangeSet(ctx, id, preview.Token, "owner", nil); err == nil {
				t.Fatal("rebased without audit")
			}
			reviews, err := st.ListChangeSets(ctx, store.ChangeSetFilter{ServiceID: producer, Status: domain.ChangeSetPending})
			requireOK(t, err)
			if len(reviews) != 1 || reviews[0].ID != id {
				t.Fatal("rejected rebase changed history")
			}
			out := make(chan error, 2)
			for range 2 {
				go func() { _, err := c.RebaseChangeSet(ctx, id, preview.Token, "owner", nil); out <- err }()
			}
			good, bad := 0, 0
			for range 2 {
				err := <-out
				if err == nil {
					good++
				} else if errors.Is(err, domain.ErrConflict) {
					bad++
				} else {
					t.Error(err)
				}
			}
			if good != 1 || bad != 1 {
				t.Fatalf("%d succeeded, %d conflicts", good, bad)
			}
			old, err := c.GetReview(ctx, id)
			requireOK(t, err)
			if old.ChangeSet.Status != domain.ChangeSetWithdrawn || len(old.Acknowledgments) != 1 {
				t.Fatal("lost review history")
			}
			reviews, err = st.ListChangeSets(ctx, store.ChangeSetFilter{ServiceID: producer, Status: domain.ChangeSetPending})
			requireOK(t, err)
			if len(reviews) != 1 || reviews[0].ID == id {
				t.Fatal("missing replacement")
			}
			next := reviews[0].ID
			replacement, err := c.GetReview(ctx, next)
			requireOK(t, err)
			if old.ChangeSet.CommitSHA != proposed.CommitSHA || replacement.ChangeSet.SourceRef != proposed.SourceRef || replacement.ChangeSet.CommitSHA != "" {
				t.Fatal("merged contract must keep the PR reference without claiming the original revision")
			}
			if old.ReplacementChangeSetID != next || replacement.ReplacesChangeSetID != id {
				t.Fatalf("missing rebase links from %q to %q", id, next)
			}
			before, err := st.GetActiveContract(ctx, ifaceID)
			requireOK(t, err)
			if before.ID != active.ID {
				t.Fatal("rebase published")
			}
			for i, caller := range []string{web, late, billing} {
				cs, contracts, err := c.Acknowledge(ctx, next, caller, domain.AckApproved, "consumer", "ok", nil)
				requireOK(t, err)
				if i < 2 && (cs.Status != domain.ChangeSetPending || len(contracts) > 0) {
					t.Fatal("approval carried over")
				}
				if i == 2 && (len(contracts) != 1 || contracts[0].RawSpec != merged.RawSpec) {
					t.Fatal("published a different contract")
				}
			}
		})
	}
}

func TestRebaseOverlap(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	requireOK(t, err)
	defer st.Close()
	c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
	requireOK(t, st.CreateService(ctx, &domain.Service{ID: "orders", Name: "orders"}))
	_, err = c.Publish(ctx, submission("orders", ordersHTTPv1))
	requireOK(t, err)
	proposal, err := c.Publish(ctx, submission("orders", ordersHTTPv2BreakCurrency))
	requireOK(t, err)
	id := proposal.ChangeSet.ID
	update := strings.Replace(ordersHTTPv1, "1.0.0", "1.0.1", 1)
	result, err := c.Publish(ctx, submission("orders", update))
	requireOK(t, err)
	plan, err := c.PreviewRebase(ctx, id, nil)
	requireOK(t, err)
	if plan.Status != "conflict" || len(plan.Conflicts) != 1 || len(plan.Conflicts[0].Overlaps) != 1 || plan.Token != "" || plan.Check != nil {
		t.Fatalf("expected one overlap: %+v", plan)
	}
	overlap := plan.Conflicts[0].Overlaps[0]
	if overlap.Path != "/info/version" || !strings.Contains(*overlap.Base, "1.0.0") || !strings.Contains(*overlap.Active, "1.0.1") || !strings.Contains(*overlap.Proposed, "2.0.0") {
		t.Fatalf("wrong overlap %+v", overlap)
	}
	choices := coordinator.RebaseChoices{"public": {ActiveContractID: result.Contracts[0].ID, Paths: map[string]string{overlap.Path: "proposed"}}}
	plan, err = c.PreviewRebase(ctx, id, choices)
	requireOK(t, err)
	if plan.Status != "ready" || plan.Token == "" {
		t.Fatal("resolution not checked")
	}
	choices["public"].Paths[overlap.Path] = "active"
	if _, err := c.RebaseChangeSet(ctx, id, plan.Token, "owner", choices); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("choices changed without a recheck")
	}
	_, err = c.Publish(ctx, submission("orders", strings.Replace(update, "1.0.1", "1.0.2", 1)))
	requireOK(t, err)
	if _, err := c.PreviewRebase(ctx, id, choices); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("applied decision to a new version")
	}
}

// Edits to independent keys can still contradict one another. Only a
// valid combined document should result in a replacement token.
func TestRebaseCombinedConstraints(t *testing.T) {
	limit := func(doc, rule string) string {
		return strings.Replace(doc, "type: string", "type: string\n                    "+rule, 1)
	}
	const definition = "\ncomponents: {schemas: {Code: {type: string}}}\n"
	cases := []struct {
		name, base, active, proposed string
		want                         []string
	}{
		{"empty range", ordersHTTPv1, limit(ordersHTTPv1, "minLength: 5"), limit(ordersHTTPv2BreakCurrency, "maxLength: 3"), []string{"minLength", "maxLength", "id"}},
		{"single length", ordersHTTPv1, limit(ordersHTTPv1, "minLength: 5"), limit(ordersHTTPv2BreakCurrency, "maxLength: 5"), nil},
		{"deleted target", ordersHTTPv1 + definition, ordersHTTPv1, strings.Replace(ordersHTTPv2BreakCurrency, "type: string", "$ref: '#/components/schemas/Code'", 1) + definition, []string{"cannot resolve", "Code"}},
	}
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					svc := &domain.Service{Name: uuid.NewString()}
					requireOK(t, st.CreateService(ctx, svc))
					_, err := c.Publish(ctx, submission(svc.ID, tc.base))
					requireOK(t, err)
					proposal, err := c.Publish(ctx, submission(svc.ID, tc.proposed))
					requireOK(t, err)
					if proposal.ChangeSet == nil {
						t.Fatal("no proposal")
					}
					id := proposal.ChangeSet.ID
					active, err := c.Publish(ctx, submission(svc.ID, tc.active))
					requireOK(t, err)
					if len(active.Contracts) != 1 {
						t.Fatal("could not publish active constraint")
					}
					plan, err := c.PreviewRebase(ctx, id, nil)
					requireOK(t, err)
					if tc.want == nil {
						if plan.Status != "ready" || plan.Token == "" || plan.Check == nil || len(plan.Conflicts) > 0 {
							t.Fatalf("blocked compatible bounds: %+v", plan)
						}
						return
					}
					if plan.Status != "conflict" || plan.Token != "" || plan.Check != nil || len(plan.Conflicts) != 1 {
						t.Fatalf("incompatible merge was offered: %s, token=%t, plan=%t", plan.Status, plan.Token != "", plan.Check != nil)
					}
					issue := plan.Conflicts[0]
					for _, key := range tc.want {
						if !strings.Contains(issue.Message, key) {
							t.Errorf("missing %s in %q", key, issue.Message)
						}
					}
					if _, err = c.RebaseChangeSet(ctx, id, "stale", "owner", nil); !errors.Is(err, domain.ErrConflict) {
						t.Fatal("applied a blocked rebase")
					}
					current, err := st.GetChangeSet(ctx, id)
					requireOK(t, err)
					if current.Status != proposal.ChangeSet.Status {
						t.Fatalf("changed the old review: %v", current.Status)
					}
				})
			}
		})
	}
}
