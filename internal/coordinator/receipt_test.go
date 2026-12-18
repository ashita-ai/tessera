package coordinator_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

var receiptFailure = errors.New("receipt write failed")

type failedRecorder struct{ store.Store }

func (s failedRecorder) WithServiceTx(ctx context.Context, id string, fn func(store.Store) error) error {
	return s.Store.WithServiceTx(ctx, id, func(tx store.Store) error { return fn(failedRecorder{tx}) })
}
func (s failedRecorder) AppendRelease(ctx context.Context, record store.ReleaseRecord, ids []string) error {
	// Fail after the event, receipt and every contract link were inserted.
	if err := s.Store.AppendRelease(ctx, record, ids); err != nil {
		return err
	}
	return receiptFailure
}

func TestReceiptAtomicity(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			reg := engine.NewRegistry(openapi.New())
			c := coordinator.New(st, reg, nil, false)
			broken := coordinator.New(failedRecorder{st}, reg, nil, false)
			producer, consumer := impactService(t, st), impactService(t, st)
			initial := submission(producer, ordersHTTPv1, ordersHTTPv1)
			if _, err := broken.Publish(ctx, initial); !errors.Is(err, receiptFailure) {
				t.Fatal(err)
			}
			ifaces, err := st.ListInterfacesByService(ctx, producer)
			requireOK(t, err)
			events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityType: "service", EntityID: producer})
			requireOK(t, err)
			if len(ifaces) != 0 || len(events) != 0 {
				t.Fatal("partial automatic publication")
			}
			base, err := c.Publish(ctx, initial)
			requireOK(t, err)
			for _, contract := range base.Contracts {
				r, err := c.GetReceipt(ctx, store.ReleaseLookup{ContractID: contract.ID})
				requireOK(t, err)
				if r.ReceiptRef != *base.Receipt || r.Document.Decision != "automatic" || len(r.Document.Interfaces) != 2 {
					t.Fatal(r)
				}
			}
			d := &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: consumer, Source: domain.SourceDeclared, InterfaceID: base.Contracts[0].InterfaceID, OperationKey: "GET /orders/{id}"}
			requireOK(t, st.UpsertDependency(ctx, d))
			change := submission(producer, ordersHTTPv2BreakCurrency)
			if _, err := broken.Publish(ctx, change); !errors.Is(err, receiptFailure) {
				t.Fatal(err)
			}
			reviews, err := st.ListChangeSets(ctx, store.ChangeSetFilter{ServiceID: producer})
			requireOK(t, err)
			if len(reviews) != 0 {
				t.Fatal("partial proposal")
			}
			pending, err := c.Publish(ctx, change)
			requireOK(t, err)
			id := pending.ChangeSet.ID
			failed, err := broken.Respond(ctx, id, coordinator.ConsumerResponse{ConsumerServiceID: consumer, Response: domain.AckApproved, Actor: "reviewer"})
			if !errors.Is(err, receiptFailure) || failed.PublicationReceipt != nil || failed.AcknowledgmentID != "" || len(failed.PublishedContracts) > 0 || failed.ChangeSet != nil {
				t.Fatal(err, failed)
			}
			r, err := c.GetReview(ctx, id)
			requireOK(t, err)
			active, err := st.GetActiveContract(ctx, d.InterfaceID)
			requireOK(t, err)
			events, err = st.ListAuditEvents(ctx, store.AuditFilter{EntityType: "changeset", EntityID: id})
			requireOK(t, err)
			if r.ChangeSet.Status != domain.ChangeSetPending || len(r.Acknowledgments) != 0 || active.ID != base.Contracts[0].ID || len(events) != 1 || events[0].ID != pending.Receipt.ID || r.PublicationReceipt != nil {
				t.Fatal("partial approval or audit entry")
			}
			if _, err := c.GetReceipt(ctx, store.ReleaseLookup{ChangeSetID: id}); !errors.Is(err, domain.ErrNotFound) {
				t.Fatal("proposal returned for unpublished review", err)
			}
			_, published, err := c.Acknowledge(ctx, id, consumer, domain.AckApproved, "unverified", "secret notes", nil)
			requireOK(t, err)
			receipt, err := c.GetReceipt(ctx, store.ReleaseLookup{ContractID: published[0].ID})
			requireOK(t, err)
			doc := receipt.Document
			if doc.Interfaces[0].BaselineContractID != base.Contracts[0].ID || doc.Proposal == nil || *doc.Proposal != *pending.Receipt || doc.Decision != "approved" || len(doc.Obligations) != 1 || !doc.Obligations[0].Satisfied || doc.Obligations[0].AuthenticatedBy != nil || doc.Obligations[0].ResponseEventID == "" {
				t.Fatal(doc)
			}
			before, err := json.Marshal(receipt)
			requireOK(t, err)
			for _, secret := range []string{"unverified", "secret notes", "raw_spec"} {
				if strings.Contains(string(before), secret) {
					t.Fatal("unexpected free-form data")
				}
			}
			requireOK(t, st.DeleteDependency(ctx, d.ID))
			after, err := c.GetReceipt(ctx, store.ReleaseLookup{ChangeSetID: id})
			requireOK(t, err)
			raw, err := json.Marshal(after)
			requireOK(t, err)
			if string(before) != string(raw) {
				t.Fatal("historical receipt changed after declaration removal")
			}
		})
	}
}

func TestOverriddenReceiptKeepsUnmetObligations(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			for _, direct := range []bool{false, true} {
				producer, consumer := impactService(t, st), impactService(t, st)
				_, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
				requireOK(t, err)
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: consumer, ProducerServiceID: producer, Source: domain.SourceDeclared, OperationKey: "*"}))
				change := submission(producer, ordersHTTPv2BreakCurrency)
				change.Force = direct
				if direct {
					change.ForceReason = "expedite"
				}
				result, err := c.Publish(ctx, change)
				requireOK(t, err)
				contracts := result.Contracts
				if !direct {
					_, _, err = c.Acknowledge(ctx, result.ChangeSet.ID, consumer, domain.AckBlocked, "consumer", "blocked", nil)
					requireOK(t, err)
					_, contracts, err = c.ForcePublishChangeSet(ctx, result.ChangeSet.ID, "admin", "expedite")
					requireOK(t, err)
				}
				receipt, err := c.GetReceipt(ctx, store.ReleaseLookup{ContractID: contracts[0].ID})
				requireOK(t, err)
				doc := receipt.Document
				if doc.Decision != "overridden" || len(doc.Obligations) != 1 || doc.Obligations[0].Satisfied || (!direct && doc.Obligations[0].Response != domain.AckBlocked) {
					t.Fatal(doc)
				}
				checkRelease(t, c, contracts[0].ID, "override")
			}
		})
	}
}
