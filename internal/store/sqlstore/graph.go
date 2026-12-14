package sqlstore

import (
	"context"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// GraphSummaries reads all node badges from one statement. Aggregate each
// one-to-many relation independently to avoid multiplying traffic counts by
// the number of interfaces or proposals. Raw specs and reviews stay in SQL.
func (s *SQLStore) GraphSummaries(ctx context.Context, environment string) (map[string]store.GraphSummary, error) {
	length := "json_array_length(c.operations)"
	if s.dialect == DialectPostgres {
		// Older contracts can contain JSON null instead of an empty array.
		length = "jsonb_array_length(NULLIF(c.operations, 'null'::jsonb))"
	}
	live := "SELECT id, name FROM services WHERE deleted_at IS NULL"
	var args []any
	if environment != "" {
		live += " AND environment = ?"
		args = append(args, environment)
	}
	query := `WITH live AS (` + live + `)
  SELECT i.service_id, 'interface', i.protocol, COUNT(*), COALESCE(SUM(` + length + `),0)
  FROM service_interfaces i JOIN live l ON l.id=i.service_id
  LEFT JOIN contracts c ON c.id=i.active_contract_id
  WHERE i.deleted_at IS NULL GROUP BY i.service_id,i.protocol
  UNION ALL
  SELECT o.service_id, 'traffic', '', SUM(o.call_count), SUM(o.error_count)
  FROM observed_operations o JOIN live l ON l.id=o.service_id GROUP BY o.service_id
  UNION ALL
  SELECT DISTINCT p.service_id, 'pending', '', 0, 0
  FROM changesets p JOIN live l ON l.id=p.service_id WHERE p.status='pending'
  UNION ALL
  SELECT DISTINCT b.service_id, 'alias', b.name, 0, 0
  FROM (` + resolvedBindings + `) b JOIN live l ON l.id=b.service_id WHERE b.kind='Service' AND b.name<>l.name`
	rows, err := s.db.QueryContext(ctx, s.rebind(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]store.GraphSummary)
	for rows.Next() {
		var id, kind, key string
		var first, second int64
		if err := rows.Scan(&id, &kind, &key, &first, &second); err != nil {
			return nil, err
		}
		summary := result[id]
		switch kind {
		case "interface":
			summary.Protocols = append(summary.Protocols, domain.Protocol(key))
			summary.Interfaces += int(first)
			summary.Operations += int(second)
		case "traffic":
			summary.Calls, summary.Errors = first, second
		case "pending":
			summary.Pending = true
		case "alias":
			summary.ServiceAliases = append(summary.ServiceAliases, key)
		}
		result[id] = summary
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, summary := range result {
		slices.Sort(summary.Protocols)
		slices.Sort(summary.ServiceAliases)
	}
	return result, nil
}
