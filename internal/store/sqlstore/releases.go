package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func (s *SQLStore) AppendRelease(ctx context.Context, r store.ReleaseRecord, contractIDs []string) error {
	if s.db == s.pool || s.snapshot {
		return fmt.Errorf("release receipt requires the publication transaction")
	}
	q := s.rebind(`INSERT INTO release_receipts (id,changeset_id,phase,sha256,document) VALUES (?,NULLIF(?,''),?,?,?)`)
	if _, err := s.db.ExecContext(ctx, q, r.ID, r.ChangeSetID, r.Phase, r.SHA256, r.Document); err != nil {
		return err
	}
	for _, id := range contractIDs {
		if _, err := s.db.ExecContext(ctx, s.rebind("INSERT INTO release_contracts (contract_id,receipt_id) VALUES (?,?)"), id, r.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLStore) GetRelease(ctx context.Context, l store.ReleaseLookup) (*store.ReleaseRecord, error) {
	q := `SELECT r.id,COALESCE(r.changeset_id,''),r.phase,r.sha256,r.document,a.payload FROM release_receipts r LEFT JOIN audit_events a ON a.id=r.id `
	id := l.ID
	var args []any
	switch {
	case l.ID != "" && l.ContractID == "" && l.ChangeSetID == "" && l.Phase == "":
		q += "WHERE r.id = ?"
		args = []any{id}
	case l.ContractID != "" && l.ID == "" && l.ChangeSetID == "" && l.Phase == "":
		q += "JOIN release_contracts c ON c.receipt_id=r.id WHERE c.contract_id = ?"
		id = l.ContractID
		args = []any{id}
	case l.ChangeSetID != "" && l.ID == "" && l.ContractID == "" && (l.Phase == "published" || l.Phase == "proposed"):
		q += "WHERE r.changeset_id = ? AND r.phase = ?"
		id = l.ChangeSetID
		args = []any{id, l.Phase}
	default:
		return nil, domain.InvalidInput("specify one receipt ID, contract ID or ChangeSet with a recorded phase")
	}
	var r store.ReleaseRecord
	var payload []byte
	err := s.db.QueryRowContext(ctx, s.rebind(q), args...).Scan(&r.ID, &r.ChangeSetID, &r.Phase, &r.SHA256, &r.Document, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NotFound("release receipt", id)
	}
	if err != nil {
		return nil, err
	}
	var event struct {
		Digest string `json:"receipt_sha256"`
	}
	if json.Unmarshal(payload, &event) != nil || event.Digest == "" || event.Digest != r.SHA256 {
		return nil, domain.Conflict("RECEIPT_INVALID", "The release digest does not match its audit event.")
	}
	return &r, nil
}
