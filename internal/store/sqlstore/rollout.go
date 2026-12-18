package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// WithServiceTx serializes writers for the entire publication. Sequence
// numbers avoid depending on wall clocks or the order of UUIDs.
func (s *SQLStore) AppendRollout(ctx context.Context, r store.RolloutRecord) error {
	if s.db == s.pool || s.snapshot {
		return fmt.Errorf("rollout requires the producer transaction")
	}
	q := s.rebind(`INSERT INTO rollout_events (id,publication_id,position,consumer_id,sha256,document)
 SELECT ?,?,COALESCE(MAX(position),0)+1,?,?,? FROM rollout_events WHERE publication_id=?`)
	_, err := s.db.ExecContext(ctx, q, r.ID, r.PublicationID, r.ConsumerID, r.SHA256, r.Document, r.PublicationID)
	return err
}

// Return the current proposal followed by the last response of each
// consumer since that proposal. Keep old statements for audit only.
func (s *SQLStore) CurrentRollout(ctx context.Context, publicationID string) ([]store.RolloutRecord, error) {
	q := s.rebind(`WITH latest AS (
  SELECT MAX(position) AS pos FROM rollout_events
  WHERE publication_id=? AND position >= (
    SELECT MAX(position) FROM rollout_events WHERE publication_id=? AND consumer_id=''
  ) GROUP BY consumer_id
 )
 SELECT r.id,r.consumer_id,r.sha256,r.document,a.payload FROM rollout_events r
 JOIN latest l ON l.pos=r.position
 LEFT JOIN audit_events a ON a.id=r.id
 WHERE publication_id=? ORDER BY r.position`)
	rows, err := s.db.QueryContext(ctx, q, publicationID, publicationID, publicationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []store.RolloutRecord
	for rows.Next() {
		r := store.RolloutRecord{PublicationID: publicationID}
		var raw []byte
		if err := rows.Scan(&r.ID, &r.ConsumerID, &r.SHA256, &r.Document, &raw); err != nil {
			return nil, err
		}
		var event struct {
			SHA256        string `json:"rollout_sha256"`
			PublicationID string `json:"publication_id"`
			ConsumerID    string `json:"consumer_id"`
		}
		if json.Unmarshal(raw, &event) != nil || event.SHA256 != r.SHA256 || event.PublicationID != publicationID || event.ConsumerID != r.ConsumerID {
			return nil, domain.Conflict("ROLLOUT_INVALID", "The rollout record does not match its audit event.")
		}
		records = append(records, r)
	}
	return records, rows.Err()
}
