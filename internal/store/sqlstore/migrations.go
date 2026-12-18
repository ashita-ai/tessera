package sqlstore

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
)

const (
	dependencyTable = `CREATE TABLE IF NOT EXISTS service_dependencies (
		id TEXT PRIMARY KEY,
		consumer_service_id TEXT NOT NULL REFERENCES services(id),
		producer_service_id TEXT NOT NULL REFERENCES services(id),
		interface_id TEXT NOT NULL DEFAULT '',
		operation_key TEXT NOT NULL DEFAULT '*',
		release_condition {{JSON}},
		used_fields {{JSON}} NOT NULL DEFAULT '[]',
		source TEXT NOT NULL DEFAULT 'declared',
		status TEXT NOT NULL DEFAULT 'active',
		pinned_version TEXT NOT NULL DEFAULT '',
		call_site TEXT NOT NULL DEFAULT '',
		call_count BIGINT NOT NULL DEFAULT 0,
		linked_server_spans BIGINT NOT NULL DEFAULT 0,
		last_linked_at TEXT,
		error_count BIGINT NOT NULL DEFAULT 0,
		latency_p50_ms DOUBLE PRECISION NOT NULL DEFAULT 0,
		latency_p95_ms DOUBLE PRECISION NOT NULL DEFAULT 0,
		latency_p99_ms DOUBLE PRECISION NOT NULL DEFAULT 0,
		confidence DOUBLE PRECISION NOT NULL DEFAULT 1.0,
		first_seen_at TEXT NOT NULL,
		last_seen_at TEXT NOT NULL,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		UNIQUE(consumer_service_id, producer_service_id, operation_key, source, interface_id)
	)`
	dependencyProducerIndex = `CREATE INDEX IF NOT EXISTS idx_deps_producer ON service_dependencies(producer_service_id)`
	dependencyConsumerIndex = `CREATE INDEX IF NOT EXISTS idx_deps_consumer ON service_dependencies(consumer_service_id)`
	dependencyOriginsTable  = `CREATE TABLE IF NOT EXISTS static_dependency_origins (
		dependency_id TEXT NOT NULL REFERENCES service_dependencies(id) ON DELETE CASCADE,
		origin TEXT NOT NULL,
		namespace TEXT NOT NULL,
		call_site TEXT NOT NULL,
		confidence DOUBLE PRECISION NOT NULL,
		PRIMARY KEY (dependency_id, origin, namespace)
	)`
	dependencyOriginIndex = `CREATE INDEX IF NOT EXISTS idx_static_origins_scope ON static_dependency_origins(origin, namespace)`
)

var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS teams (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		slug TEXT NOT NULL UNIQUE,
		slack_channel TEXT NOT NULL DEFAULT '',
		slack_webhook_url TEXT NOT NULL DEFAULT '',
		metadata {{JSON}} NOT NULL DEFAULT '{}',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		deleted_at TEXT
	)`,
	`CREATE TABLE IF NOT EXISTS services (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		display_name TEXT NOT NULL DEFAULT '',
		description TEXT NOT NULL DEFAULT '',
		environment TEXT NOT NULL DEFAULT 'production',
		owner_team_id TEXT NOT NULL DEFAULT '',
		kind TEXT NOT NULL DEFAULT 'service',
		language TEXT NOT NULL DEFAULT '',
		runtime_needs {{JSON}},
		repo_url TEXT NOT NULL DEFAULT '',
		repo_path TEXT NOT NULL DEFAULT '',
		otel_service_name TEXT NOT NULL,
		tier TEXT NOT NULL DEFAULT 'standard',
		tags {{JSON}} NOT NULL DEFAULT '[]',
		metadata {{JSON}} NOT NULL DEFAULT '{}',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		deleted_at TEXT
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS uq_services_name_env_active
		ON services(name, environment) WHERE deleted_at IS NULL`,
	`CREATE INDEX IF NOT EXISTS idx_services_otel_name ON services(otel_service_name)`,
	`CREATE INDEX IF NOT EXISTS idx_services_owner_team ON services(owner_team_id)`,
	`CREATE TABLE IF NOT EXISTS kubernetes_bindings (
		namespace TEXT NOT NULL,
		kind TEXT NOT NULL,
		name TEXT NOT NULL,
		service_id TEXT NOT NULL REFERENCES services(id),
		PRIMARY KEY (namespace, kind, name)
	)`,

	`CREATE TABLE IF NOT EXISTS repo_service_bindings (
  origin TEXT NOT NULL,
  namespace TEXT NOT NULL,
  name TEXT NOT NULL,
  service_id TEXT NOT NULL REFERENCES services(id),
  PRIMARY KEY (origin, namespace, name)
 )`,
	`CREATE INDEX IF NOT EXISTS idx_repo_service_lookup ON repo_service_bindings(namespace, name, service_id)`,
	`CREATE TABLE IF NOT EXISTS kubernetes_discovery_scopes (namespace TEXT PRIMARY KEY)`,
	`INSERT INTO kubernetes_discovery_scopes(namespace)
   SELECT DISTINCT namespace FROM kubernetes_bindings WHERE namespace <> '' ON CONFLICT DO NOTHING`,

	`CREATE TABLE IF NOT EXISTS service_interfaces (
		id TEXT PRIMARY KEY,
		service_id TEXT NOT NULL REFERENCES services(id),
		name TEXT NOT NULL,
		protocol TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		compatibility_mode TEXT NOT NULL DEFAULT 'backward',
		semver_mode TEXT NOT NULL DEFAULT 'auto',
		base_path TEXT NOT NULL DEFAULT '',
		active_contract_id TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		deleted_at TEXT
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS uq_interfaces_service_name_active
		ON service_interfaces(service_id, name) WHERE deleted_at IS NULL`,
	`CREATE INDEX IF NOT EXISTS idx_interfaces_service ON service_interfaces(service_id)`,

	`CREATE TABLE IF NOT EXISTS contracts (
		id TEXT PRIMARY KEY,
		interface_id TEXT NOT NULL REFERENCES service_interfaces(id),
		service_id TEXT NOT NULL REFERENCES services(id),
		version TEXT NOT NULL,
		protocol TEXT NOT NULL,
		raw_spec TEXT NOT NULL,
		spec_hash TEXT NOT NULL,
		operations {{JSON}} NOT NULL DEFAULT '[]',
		guarantees {{JSON}},
		status TEXT NOT NULL DEFAULT 'active',
		published_by_team TEXT NOT NULL,
		published_by TEXT NOT NULL DEFAULT '',
		commit_sha TEXT NOT NULL DEFAULT '',
		published_at TEXT NOT NULL,
		UNIQUE(interface_id, version)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_contracts_interface_status ON contracts(interface_id, status)`,
	`CREATE INDEX IF NOT EXISTS idx_contracts_service ON contracts(service_id)`,

	dependencyTable,
	dependencyProducerIndex,
	dependencyConsumerIndex,
	dependencyOriginsTable,
	dependencyOriginIndex,

	`CREATE TABLE IF NOT EXISTS service_endpoints (
		origin TEXT NOT NULL,
		service_id TEXT NOT NULL REFERENCES services(id),
		host TEXT NOT NULL DEFAULT '',
		base_path TEXT NOT NULL DEFAULT '',
		source TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (origin, service_id, host, base_path, source)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_service_endpoints_service ON service_endpoints(service_id)`,

	`CREATE TABLE IF NOT EXISTS outbound_calls (
		origin TEXT NOT NULL,
		consumer_service_id TEXT NOT NULL REFERENCES services(id),
		protocol TEXT NOT NULL,
		operation_key TEXT NOT NULL DEFAULT '',
		target_host TEXT NOT NULL DEFAULT '',
		target_env TEXT NOT NULL DEFAULT '',
		call_site TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (origin, consumer_service_id, protocol, operation_key, target_host, target_env, call_site)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_outbound_calls_consumer ON outbound_calls(consumer_service_id)`,

	`CREATE TABLE IF NOT EXISTS observed_operations (
		id TEXT PRIMARY KEY,
		service_id TEXT NOT NULL REFERENCES services(id),
		protocol TEXT NOT NULL,
		operation_key TEXT NOT NULL,
		call_count BIGINT NOT NULL DEFAULT 0,
		error_count BIGINT NOT NULL DEFAULT 0,
		latency_p50_ms DOUBLE PRECISION NOT NULL DEFAULT 0,
		latency_p95_ms DOUBLE PRECISION NOT NULL DEFAULT 0,
		latency_p99_ms DOUBLE PRECISION NOT NULL DEFAULT 0,
		first_seen_at TEXT NOT NULL,
		last_seen_at TEXT NOT NULL,
		UNIQUE(service_id, protocol, operation_key)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_observed_ops_service ON observed_operations(service_id)`,

	`CREATE TABLE IF NOT EXISTS changesets (
		id TEXT PRIMARY KEY,
		service_id TEXT NOT NULL REFERENCES services(id),
		title TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		source_ref TEXT NOT NULL DEFAULT '',
		commit_sha TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'pending',
		change_type TEXT NOT NULL,
		proposed_by_team_id TEXT NOT NULL,
		proposed_by_actor TEXT NOT NULL DEFAULT '',
		changes {{JSON}} NOT NULL DEFAULT '[]',
		affected_services {{JSON}} NOT NULL DEFAULT '[]',
		force_published INTEGER NOT NULL DEFAULT 0,
		force_reason TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		resolved_at TEXT,
		expires_at TEXT
	)`,
	`CREATE INDEX IF NOT EXISTS idx_changesets_service_status ON changesets(service_id, status)`,

	`CREATE TABLE IF NOT EXISTS acknowledgments (
		id TEXT PRIMARY KEY,
		changeset_id TEXT NOT NULL REFERENCES changesets(id),
		consumer_service_id TEXT NOT NULL REFERENCES services(id),
		consumer_team_id TEXT NOT NULL,
		response TEXT NOT NULL,
		actor TEXT NOT NULL DEFAULT '',
		migration_deadline TEXT,
		notes TEXT NOT NULL DEFAULT '',
		responded_at TEXT NOT NULL,
		UNIQUE(changeset_id, consumer_service_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_acks_changeset ON acknowledgments(changeset_id)`,

	`CREATE TABLE IF NOT EXISTS audit_events (
		id TEXT PRIMARY KEY,
		entity_type TEXT NOT NULL,
		entity_id TEXT NOT NULL,
		action TEXT NOT NULL,
		actor TEXT NOT NULL DEFAULT '',
		actor_type TEXT NOT NULL DEFAULT 'system',
		payload {{JSON}} NOT NULL DEFAULT '{}',
		occurred_at TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_entity ON audit_events(entity_type, entity_id)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_occurred ON audit_events(occurred_at DESC)`,

	`CREATE TABLE IF NOT EXISTS release_receipts (
		id TEXT PRIMARY KEY REFERENCES audit_events(id),
		changeset_id TEXT REFERENCES changesets(id),
		phase TEXT NOT NULL CHECK (phase IN ('proposed','published')),
		sha256 TEXT NOT NULL,
		document TEXT NOT NULL,
		UNIQUE (changeset_id, phase)
	)`,
	`CREATE TABLE IF NOT EXISTS release_contracts (
		contract_id TEXT PRIMARY KEY REFERENCES contracts(id),
		receipt_id TEXT NOT NULL REFERENCES release_receipts(id)
	)`,
	`CREATE TABLE IF NOT EXISTS rollout_events (
		id TEXT PRIMARY KEY REFERENCES audit_events(id),
		publication_id TEXT NOT NULL REFERENCES release_receipts(id),
		position INTEGER NOT NULL,
		consumer_id TEXT NOT NULL,
		sha256 TEXT NOT NULL,
		document TEXT NOT NULL,
		UNIQUE(publication_id, position)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_rollout_consumer ON rollout_events(publication_id, consumer_id, position)`,

	`CREATE TABLE IF NOT EXISTS api_keys (
		id TEXT PRIMARY KEY,
		key_hash TEXT NOT NULL UNIQUE,
		key_prefix TEXT NOT NULL,
		name TEXT NOT NULL,
		team_id TEXT NOT NULL REFERENCES teams(id),
		scopes {{JSON}} NOT NULL DEFAULT '["read"]',
		agent_name TEXT NOT NULL DEFAULT '',
		agent_framework TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		expires_at TEXT,
		last_used_at TEXT,
		revoked_at TEXT
	)`,
	`CREATE INDEX IF NOT EXISTS idx_api_keys_team ON api_keys(team_id)`,

	`CREATE TABLE IF NOT EXISTS webhooks (
		id TEXT PRIMARY KEY,
		team_id TEXT NOT NULL DEFAULT '',
		kind TEXT NOT NULL DEFAULT 'webhook',
		url TEXT NOT NULL,
		secret TEXT NOT NULL DEFAULT '',
		events {{JSON}} NOT NULL DEFAULT '[]',
		enabled INTEGER NOT NULL DEFAULT 1,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_webhooks_team ON webhooks(team_id)`,

	`CREATE TABLE IF NOT EXISTS repos (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		git_url TEXT NOT NULL,
		default_branch TEXT NOT NULL DEFAULT 'main',
		owner_team_id TEXT NOT NULL DEFAULT '',
		spec_paths {{JSON}} NOT NULL DEFAULT '[]',
		sync_enabled INTEGER NOT NULL DEFAULT 1,
		poll_interval_seconds INTEGER NOT NULL DEFAULT 300,
		last_synced_at TEXT,
		last_synced_commit TEXT NOT NULL DEFAULT '',
		last_sync_error TEXT NOT NULL DEFAULT '',
		last_sync_summary {{JSON}},
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		deleted_at TEXT
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS uq_repos_name_active
		ON repos(name) WHERE deleted_at IS NULL`,
	`CREATE INDEX IF NOT EXISTS idx_repos_owner_team ON repos(owner_team_id)`,
}

var incrementalAlterStatements = []string{
	`ALTER TABLE service_dependencies ADD COLUMN last_linked_at TEXT`,
	`ALTER TABLE service_dependencies ADD COLUMN linked_server_spans BIGINT NOT NULL DEFAULT 0`,
	`ALTER TABLE service_dependencies ADD COLUMN release_condition {{JSON}}`,
	`ALTER TABLE changesets ADD COLUMN commit_sha TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE service_dependencies ADD COLUMN call_site TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE services ADD COLUMN kind TEXT NOT NULL DEFAULT 'service'`,
	`ALTER TABLE services ADD COLUMN language TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE services ADD COLUMN runtime_needs {{JSON}}`,
}

// Fingerprint both sets of ordered statements so a new migration is applied
// once without a separate version counter. No SQL statement can contain NUL.
func migrationFingerprint() string {
	h := sha256.New()
	for _, group := range [][]string{schemaStatements, incrementalAlterStatements} {
		for _, stmt := range group {
			h.Write([]byte(stmt))
			h.Write([]byte{0})
		}
		h.Write([]byte{0})
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (s *SQLStore) migrate(ctx context.Context) error {
	if s.dialect == DialectSQLite {
		return s.migrateSQLite(ctx)
	}
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.applySchema(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLStore) migrateSQLite(ctx context.Context) error {
	// The first CREATE IF NOT EXISTS may only read an existing schema.
	// A deferred transaction then has to upgrade its snapshot to a writer,
	// which can fail immediately with SQLITE_BUSY despite busy_timeout.
	// Reserve the writer before inspecting the schema, on this connection only.
	conn, err := s.pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("lock schema: %w", err)
	}
	if err = s.applySchema(ctx, conn); err == nil {
		_, err = conn.ExecContext(ctx, "COMMIT")
	}
	if err != nil {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
	}
	return err
}

func (s *SQLStore) applySchema(ctx context.Context, tx executor) error {
	var fingerprint string
	jsonType := "TEXT"
	if s.dialect == DialectPostgres {
		jsonType = "JSONB"
		// Concurrent CREATE TABLE IF NOT EXISTS can still race while
		// PostgreSQL creates the table's composite type. Serialize schema
		// setup until commit. A failed migration releases the lock too.
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext('ashita.tessera.schema'))"); err != nil {
			return fmt.Errorf("lock schema: %w", err)
		}

		// IF NOT EXISTS on an index or column still locks its table. A
		// restarting replica must not replay DDL against active reviews.
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS tessera_migrations (
            fingerprint TEXT PRIMARY KEY,
            applied_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
        )`); err != nil {
			return fmt.Errorf("create migration history: %w", err)
		}
		fingerprint = migrationFingerprint()
		var applied bool
		if err := tx.QueryRowContext(ctx, s.rebind("SELECT EXISTS (SELECT 1 FROM tessera_migrations WHERE fingerprint = ?)"), fingerprint).Scan(&applied); err != nil {
			return fmt.Errorf("read migration history: %w", err)
		}
		if applied {
			return nil
		}
	}
	for i, stmt := range schemaStatements {
		q := strings.ReplaceAll(stmt, "{{JSON}}", jsonType)
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("migration statement %d failed: %w", i, err)
		}
	}
	for _, stmt := range incrementalAlterStatements {
		q := strings.ReplaceAll(stmt, "{{JSON}}", jsonType)
		if s.dialect == DialectPostgres {
			// A duplicate-column error would abort the whole transaction.
			q = strings.Replace(q, "ADD COLUMN ", "ADD COLUMN IF NOT EXISTS ", 1)
		}
		if _, err := tx.ExecContext(ctx, q); err != nil {
			if s.dialect == DialectSQLite && strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				continue
			}
			return fmt.Errorf("incremental migration failed: %w", err)
		}
	}
	if err := s.scopeDependencyKeys(ctx, tx); err != nil {
		return fmt.Errorf("scope dependency keys: %w", err)
	}
	if s.dialect == DialectPostgres {
		if _, err := tx.ExecContext(ctx, s.rebind("INSERT INTO tessera_migrations (fingerprint) VALUES (?)"), fingerprint); err != nil {
			return fmt.Errorf("record migration: %w", err)
		}
	}
	return nil
}
