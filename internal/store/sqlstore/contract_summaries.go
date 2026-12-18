package sqlstore

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// Stay below the bind parameter limit even on older SQLite builds.
const contractSummaryBatchSize = 500

// ActiveContractSummaries follows the same active pointers and interface order
// as ListInterfacesByService, omitting services without a published interface.
func (s *SQLStore) ActiveContractSummaries(ctx context.Context, serviceIDs []string) (map[string][]store.ActiveContractSummary, error) {
	out := make(map[string][]store.ActiveContractSummary)
	seen := make(map[string]bool)
	var ids []any
	for _, id := range serviceIDs {
		// PostgreSQL text parameters cannot represent NUL or invalid UTF-8.
		if id == "" || seen[id] || strings.ContainsRune(id, 0) || !utf8.ValidString(id) {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for batch := range slices.Chunk(ids, contractSummaryBatchSize) {
		if err := s.readContractSummaries(ctx, batch, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *SQLStore) readContractSummaries(ctx context.Context, ids []any, out map[string][]store.ActiveContractSummary) error {
	// Keep operation metadata in the database. Both projections preserve array
	// order and return [] for legacy contracts storing JSON null.
	keys := `(SELECT json_group_array(json_extract(op.value, '$.key') ORDER BY op.key)
		FROM json_each(c.operations) AS op WHERE op.type = 'object')`
	if s.dialect == DialectPostgres {
		keys = `jsonb_path_query_array(c.operations, '$[*].key')`
	}
	query := `SELECT i.service_id, i.id, c.id, c.protocol, c.published_at, c.guarantees, ` + keys + `
		FROM service_interfaces i
		JOIN services s ON s.id = i.service_id
		JOIN contracts c ON c.id = i.active_contract_id AND c.interface_id = i.id AND c.service_id = i.service_id
		WHERE i.deleted_at IS NULL AND s.deleted_at IS NULL
			AND i.service_id IN (?` + strings.Repeat(",?", len(ids)-1) + `)
		ORDER BY i.service_id, i.name, i.id`
	rows, err := s.db.QueryContext(ctx, s.rebind(query), ids...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var summary store.ActiveContractSummary
		var publishedAt, operations string
		var guarantees sql.NullString
		if err := rows.Scan(&summary.ServiceID, &summary.InterfaceID, &summary.ContractID, &summary.Protocol, &publishedAt, &guarantees, &operations); err != nil {
			return err
		}
		summary.PublishedAt = parseTime(publishedAt)
		summary.Guarantees = unmarshalJSON[*domain.ServiceGuarantees](guarantees.String, nil)
		summary.OperationKeys = unmarshalJSON(operations, []string{})
		out[summary.ServiceID] = append(out[summary.ServiceID], summary)
	}
	return rows.Err()
}
