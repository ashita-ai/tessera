package sqlstore

import (
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func TestReceiptRequiresTransactionAndMatchingAudit(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if raw := os.Getenv("TESSERA_TEST_POSTGRES"); raw != "" {
		databases["postgres"] = raw
	}
	for name, dsn := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			svc := &domain.Service{Name: uuid.NewString()}
			if err := st.CreateService(ctx, svc); err != nil {
				t.Fatal(err)
			}
			ev := &domain.AuditEvent{EntityType: "service", EntityID: svc.ID, Action: "contract.published", Payload: map[string]any{"receipt_sha256": "original"}}
			if err := st.AppendAuditEvent(ctx, ev); err != nil {
				t.Fatal(err)
			}
			record := store.ReleaseRecord{ID: ev.ID, Phase: "published", SHA256: "original", Document: "{}"}
			if err := st.AppendRelease(ctx, record, nil); err == nil {
				t.Fatal("out of transaction append")
			}
			appendReceipt := func(tx store.Store) error { return tx.AppendRelease(ctx, record, nil) }
			if err := st.WithSnapshot(ctx, appendReceipt); err == nil {
				t.Fatal("read snapshot append")
			}
			if err := st.WithServiceTx(ctx, svc.ID, appendReceipt); err != nil {
				t.Fatal(err)
			}
			if err := st.WithServiceTx(ctx, svc.ID, appendReceipt); err == nil {
				t.Fatal("receipt overwritten")
			}
			q := store.ReleaseLookup{ID: ev.ID}
			if got, err := st.GetRelease(ctx, q); err != nil || *got != record {
				t.Fatal(got, err)
			}
			if _, err := st.db.ExecContext(ctx, st.rebind("UPDATE release_receipts SET sha256=? WHERE id=?"), "substitute", ev.ID); err != nil {
				t.Fatal(err)
			}
			if got, err := st.GetRelease(ctx, q); got != nil || !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("audit mismatch accepted: %+v %v", got, err)
			}
		})
	}
}
