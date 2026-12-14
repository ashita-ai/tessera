package sqlstore

import (
	"context"

	"github.com/ashita-ai/tessera/internal/store"
)

// Stats counts live entities in one snapshot without deserializing historical
// contracts, raw specs, dependencies or pending proposals into memory.
func (s *SQLStore) Stats(ctx context.Context) (store.Stats, error) {
	const query = `WITH live AS (SELECT id FROM services WHERE deleted_at IS NULL),
		ifaces AS (SELECT id FROM service_interfaces WHERE deleted_at IS NULL AND service_id IN (SELECT id FROM live))
		SELECT
			(SELECT COUNT(*) FROM teams WHERE deleted_at IS NULL),
			(SELECT COUNT(*) FROM live),
			(SELECT COUNT(*) FROM ifaces),
			(SELECT COUNT(*) FROM contracts WHERE interface_id IN (SELECT id FROM ifaces)),
			(SELECT COUNT(*) FROM contracts WHERE interface_id IN (SELECT id FROM ifaces) AND status = 'active'),
			(SELECT COUNT(*) FROM repos WHERE deleted_at IS NULL),
			(SELECT COUNT(*) FROM changesets WHERE status = 'pending' AND service_id IN (SELECT id FROM live)),
			(SELECT COALESCE(SUM(call_count),0) FROM observed_operations WHERE service_id IN (SELECT id FROM live)),
			(SELECT COUNT(*) FROM service_dependencies WHERE status != 'rejected'
				AND consumer_service_id IN (SELECT id FROM live) AND producer_service_id IN (SELECT id FROM live))`
	var res store.Stats
	err := s.db.QueryRowContext(ctx, query).Scan(&res.Teams, &res.Services, &res.Interfaces, &res.Contracts, &res.ActiveContracts, &res.Repos, &res.PendingChangeSets, &res.ObservedCalls, &res.Dependencies)
	return res, err
}
