package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Old releases treated an operation as unique across a producer's interfaces.
// Replace that constraint in the same transaction as the rest of the schema.
// Existing IDs must survive because static evidence refers to them.
func (s *SQLStore) scopeDependencyKeys(ctx context.Context, tx executor) error {
	if s.dialect == DialectPostgres {
		// PostgreSQL may shorten long automatically generated names.
		var name string
		err := tx.QueryRowContext(ctx, `SELECT conname FROM pg_constraint
			WHERE conrelid = 'service_dependencies'::regclass AND contype = 'u'
			AND pg_get_constraintdef(oid) = 'UNIQUE (consumer_service_id, producer_service_id, operation_key, source)'`).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `ALTER TABLE service_dependencies DROP CONSTRAINT `+pgx.Identifier{name}.Sanitize()+`,
			ADD CONSTRAINT uq_dependency_scope UNIQUE (consumer_service_id, producer_service_id, operation_key, source, interface_id)`)
		return err
	}

	// SQLite cannot drop an inline UNIQUE constraint. Keep foreign keys
	// enabled throughout, copying the child rows before dropping either
	// original table. The writer lock also serializes concurrent upgrades.
	var old bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pragma_index_list('service_dependencies') AS i WHERE i.origin = 'u'
		AND (SELECT group_concat(name, ',' ORDER BY seqno) FROM pragma_index_info(i.name))
			= 'consumer_service_id,producer_service_id,operation_key,source'
	)`).Scan(&old)
	if err != nil || !old {
		return err
	}
	const origins = "dependency_id, origin, namespace, call_site, confidence"
	for _, stmt := range []string{
		"ALTER TABLE static_dependency_origins RENAME TO old_dependency_origins",
		"ALTER TABLE service_dependencies RENAME TO old_service_dependencies",
		strings.ReplaceAll(dependencyTable, "{{JSON}}", "TEXT"),
		dependencyOriginsTable,
		"INSERT INTO service_dependencies (" + dependencyColumns + ") SELECT " + dependencyColumns + " FROM old_service_dependencies",
		"INSERT INTO static_dependency_origins (" + origins + ") SELECT " + origins + " FROM old_dependency_origins",
		"DROP TABLE old_dependency_origins",
		"DROP TABLE old_service_dependencies",
		dependencyProducerIndex,
		dependencyConsumerIndex,
		dependencyOriginIndex,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
