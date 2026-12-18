package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/domain"
)

func (s *SQLStore) CreateContract(ctx context.Context, c *domain.Contract) error {
	if c.ID == "" {
		c.ID = uuid.NewString()
	}
	if c.Status == "" {
		c.Status = domain.ContractActive
	}
	if c.PublishedAt.IsZero() {
		c.PublishedAt = time.Now().UTC()
	}
	if c.Operations == nil {
		c.Operations = []domain.Operation{}
	}
	var guarantees any
	if c.Guarantees != nil {
		guarantees = marshalJSON(c.Guarantees)
	}

	q := s.rebind(`INSERT INTO contracts
		(id, interface_id, service_id, version, protocol, raw_spec, spec_hash, operations, guarantees, status, published_by_team, published_by, commit_sha, published_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := s.db.ExecContext(ctx, q,
		c.ID, c.InterfaceID, c.ServiceID, c.Version, string(c.Protocol),
		c.RawSpec, c.SpecHash, marshalJSON(c.Operations), guarantees,
		string(c.Status), c.PublishedByTeam, c.PublishedBy, c.CommitSHA, formatTime(c.PublishedAt),
	)
	if isUniqueConstraintErr(err) {
		return domain.Conflict("CONTRACT_VERSION_EXISTS", fmt.Sprintf("version %q already exists for interface", c.Version))
	}
	return err
}

func (s *SQLStore) GetContract(ctx context.Context, id string) (*domain.Contract, error) {
	q := s.rebind(`SELECT id, interface_id, service_id, version, protocol, raw_spec, spec_hash, operations, guarantees, status, published_by_team, published_by, commit_sha, published_at
		FROM contracts WHERE id = ?`)
	return scanContractRow(s.db.QueryRowContext(ctx, q, id), id)
}

func (s *SQLStore) GetContractByVersion(ctx context.Context, interfaceID, version string) (*domain.Contract, error) {
	q := s.rebind(`SELECT id, interface_id, service_id, version, protocol, raw_spec, spec_hash, operations, guarantees, status, published_by_team, published_by, commit_sha, published_at
		FROM contracts WHERE interface_id = ? AND version = ?`)
	return scanContractRow(s.db.QueryRowContext(ctx, q, interfaceID, version), version)
}

func (s *SQLStore) GetActiveContract(ctx context.Context, interfaceID string) (*domain.Contract, error) {
	q := s.rebind(`SELECT id, interface_id, service_id, version, protocol, raw_spec, spec_hash, operations, guarantees, status, published_by_team, published_by, commit_sha, published_at
		FROM contracts WHERE interface_id = ? AND status = 'active'
		ORDER BY published_at DESC LIMIT 1`)
	return scanContractRow(s.db.QueryRowContext(ctx, q, interfaceID), interfaceID)
}

func scanContractRow(row *sql.Row, lookup string) (*domain.Contract, error) {
	var c domain.Contract
	var proto, opsJSON, status, publishedAt string
	var guaranteesJSON sql.NullString
	err := row.Scan(
		&c.ID, &c.InterfaceID, &c.ServiceID, &c.Version, &proto, &c.RawSpec, &c.SpecHash,
		&opsJSON, &guaranteesJSON, &status, &c.PublishedByTeam, &c.PublishedBy, &c.CommitSHA, &publishedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NotFound("contract", lookup)
	}
	if err != nil {
		return nil, err
	}
	c.Protocol = domain.Protocol(proto)
	c.Status = domain.ContractStatus(status)
	c.Operations = unmarshalJSON(opsJSON, []domain.Operation{})
	if guaranteesJSON.Valid && guaranteesJSON.String != "" && guaranteesJSON.String != "null" {
		g := unmarshalJSON[*domain.ServiceGuarantees](guaranteesJSON.String, nil)
		c.Guarantees = g
	}
	c.PublishedAt = parseTime(publishedAt)
	return &c, nil
}

func (s *SQLStore) ListContractsByInterface(ctx context.Context, interfaceID string) ([]domain.Contract, error) {
	q := s.rebind(`SELECT id, interface_id, service_id, version, protocol, raw_spec, spec_hash, operations, guarantees, status, published_by_team, published_by, commit_sha, published_at
		FROM contracts WHERE interface_id = ? ORDER BY published_at DESC`)
	rows, err := s.db.QueryContext(ctx, q, interfaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.Contract{}
	for rows.Next() {
		var c domain.Contract
		var proto, opsJSON, status, publishedAt string
		var guaranteesJSON sql.NullString
		if err := rows.Scan(
			&c.ID, &c.InterfaceID, &c.ServiceID, &c.Version, &proto, &c.RawSpec, &c.SpecHash,
			&opsJSON, &guaranteesJSON, &status, &c.PublishedByTeam, &c.PublishedBy, &c.CommitSHA, &publishedAt,
		); err != nil {
			return nil, err
		}
		c.Protocol = domain.Protocol(proto)
		c.Status = domain.ContractStatus(status)
		c.Operations = unmarshalJSON(opsJSON, []domain.Operation{})
		if guaranteesJSON.Valid && guaranteesJSON.String != "" && guaranteesJSON.String != "null" {
			c.Guarantees = unmarshalJSON[*domain.ServiceGuarantees](guaranteesJSON.String, nil)
		}
		c.PublishedAt = parseTime(publishedAt)
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *SQLStore) DeprecateActiveContracts(ctx context.Context, interfaceID string) error {
	q := s.rebind(`UPDATE contracts SET status = 'deprecated' WHERE interface_id = ? AND status = 'active'`)
	_, err := s.db.ExecContext(ctx, q, interfaceID)
	return err
}

const dependencyInsertColumns = `id, consumer_service_id, producer_service_id, interface_id, operation_key, used_fields,
		 source, status, pinned_version, call_site, call_count, linked_server_spans, last_linked_at, error_count, latency_p50_ms, latency_p95_ms,
		 latency_p99_ms, confidence, first_seen_at, last_seen_at, created_at, updated_at`

// Routine imports and declaration edits can never install or clear policy.
const dependencyColumns = dependencyInsertColumns + ", release_condition"

func (s *SQLStore) SetReleaseCondition(ctx context.Context, id string, expected time.Time, condition *domain.ReleaseCondition) (*domain.ServiceDependency, error) {
	if expected.IsZero() {
		return nil, domain.InvalidInput("expected_updated_at is required")
	}
	var value any
	if condition != nil {
		if !condition.Valid() {
			return nil, domain.InvalidInput("invalid release condition")
		}
		value = marshalJSON(condition)
	}
	now := time.Now().UTC()
	if !now.After(expected) {
		now = expected.Add(time.Nanosecond)
	}
	q := s.rebind(`UPDATE service_dependencies SET release_condition = ?, updated_at = ?
		WHERE id = ? AND source = 'declared' AND updated_at IN (?, ?)
		RETURNING ` + dependencyColumns)
	var dep domain.ServiceDependency
	err := scanDependency(s.db.QueryRowContext(ctx, q, value, formatTime(now), id, formatTime(expected), expected.UTC().Format(time.RFC3339Nano)), &dep, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.Conflict("DECLARATION_STALE", "The declaration changed. Review it before setting a release condition.")
	}
	if err != nil {
		return nil, err
	}
	return &dep, nil
}

func (s *SQLStore) UpsertDependency(ctx context.Context, dep *domain.ServiceDependency) error {
	return s.upsertDependency(ctx, dep, true)
}

// SaveDeclaration is an optimistic edit. A zero timestamp means create only.
// An update must not recreate a declaration another reviewer has deleted.
func (s *SQLStore) SaveDeclaration(ctx context.Context, dep *domain.ServiceDependency, expected time.Time) error {
	if dep.Source != "" && dep.Source != domain.SourceDeclared {
		return domain.InvalidInput("only declared dependencies can be edited")
	}
	dep.Source = domain.SourceDeclared
	var err error
	if expected.IsZero() {
		err = s.upsertDependency(ctx, dep, false)
	} else {
		// Match both the original RFC3339Nano encoding and fixed-width timestamps.
		now := time.Now().UTC()
		if !now.After(expected) {
			now = expected.Add(time.Nanosecond)
		}
		q := s.rebind(`UPDATE service_dependencies SET
			used_fields = CASE WHEN ? THEN ? ELSE used_fields END,
			pinned_version = COALESCE(NULLIF(?, ''), pinned_version),
			status = 'active', confidence = 1.0, updated_at = ?, last_seen_at = ?
			WHERE consumer_service_id = ? AND producer_service_id = ?
			AND operation_key = ? AND interface_id = ? AND source = 'declared' AND updated_at IN (?, ?)
			RETURNING ` + dependencyColumns)
		row := s.db.QueryRowContext(ctx, q, dep.UsedFields != nil, marshalJSON(dep.UsedFields),
			dep.PinnedVersion, formatTime(now), formatTime(now),
			dep.ConsumerServiceID, dep.ProducerServiceID, dep.OperationKey, dep.InterfaceID,
			formatTime(expected), expected.UTC().Format(time.RFC3339Nano))
		err = scanDependency(row, dep, false)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Conflict("DECLARATION_STALE", "The declaration changed since you opened it. Review the latest fields before saving again.")
	}
	return err
}

func (s *SQLStore) upsertDependency(ctx context.Context, dep *domain.ServiceDependency, allowUpdate bool) error {
	// Build the insert locally. In a conflict, the generated ID and timestamps
	// may be different from the persisted row returned to the caller.
	d := *dep
	if d.LastLinkedAt != nil && (d.LinkedServerSpans == 0 || d.LastLinkedAt.IsZero() || d.LastLinkedAt.After(d.LastSeenAt)) {
		return domain.InvalidInput("a linked timestamp requires a linked server span within the observation period")
	}
	if d.LinkedServerSpans < 0 || d.LinkedServerSpans > d.CallCount || (d.LinkedServerSpans != 0 && d.Source != domain.SourceOTLP) {
		return domain.InvalidInput("linked server spans must be a subset of OTLP calls")
	}
	now := time.Now().UTC()
	if d.ID == "" {
		d.ID = uuid.NewString()
	}
	if d.OperationKey == "" {
		d.OperationKey = "*"
	}
	if d.Source == "" {
		d.Source = domain.SourceDeclared
	}
	if d.Status == "" {
		d.Status = domain.DepActive
	}
	// An explicit empty list restores full coverage. Omitted projections
	// (e.g. routine OTLP updates) leave previously declared fields intact.
	setFields := d.UsedFields != nil
	if !setFields {
		d.UsedFields = []string{}
	}
	if d.LastSeenAt.IsZero() {
		d.LastSeenAt = now
	}
	if d.FirstSeenAt.IsZero() {
		d.FirstSeenAt = d.LastSeenAt
	}

	q := s.rebind(`INSERT INTO service_dependencies
		(` + dependencyInsertColumns + `)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(consumer_service_id, producer_service_id, operation_key, source, interface_id)
		DO UPDATE SET
			used_fields = CASE WHEN ? THEN excluded.used_fields ELSE service_dependencies.used_fields END,
			status = excluded.status,
			call_site = excluded.call_site,
			pinned_version = CASE WHEN excluded.pinned_version != '' THEN excluded.pinned_version ELSE service_dependencies.pinned_version END,
			call_count = service_dependencies.call_count + excluded.call_count,
			linked_server_spans = service_dependencies.linked_server_spans + excluded.linked_server_spans,
			last_linked_at = CASE WHEN service_dependencies.last_linked_at IS NULL OR excluded.last_linked_at > service_dependencies.last_linked_at
				THEN excluded.last_linked_at ELSE service_dependencies.last_linked_at END,
			error_count = service_dependencies.error_count + excluded.error_count,
			latency_p50_ms = CASE WHEN excluded.last_seen_at >= service_dependencies.last_seen_at AND excluded.latency_p50_ms > 0 THEN excluded.latency_p50_ms ELSE service_dependencies.latency_p50_ms END,
			latency_p95_ms = CASE WHEN excluded.last_seen_at >= service_dependencies.last_seen_at AND excluded.latency_p95_ms > 0 THEN excluded.latency_p95_ms ELSE service_dependencies.latency_p95_ms END,
			latency_p99_ms = CASE WHEN excluded.last_seen_at >= service_dependencies.last_seen_at AND excluded.latency_p99_ms > 0 THEN excluded.latency_p99_ms ELSE service_dependencies.latency_p99_ms END,
			confidence = excluded.confidence,
			first_seen_at = CASE WHEN excluded.first_seen_at < service_dependencies.first_seen_at THEN excluded.first_seen_at ELSE service_dependencies.first_seen_at END,
			last_seen_at = CASE WHEN excluded.last_seen_at > service_dependencies.last_seen_at THEN excluded.last_seen_at ELSE service_dependencies.last_seen_at END,
			updated_at = excluded.updated_at
		WHERE ?
		RETURNING ` + dependencyColumns)

	row := s.db.QueryRowContext(ctx, q,
		d.ID, d.ConsumerServiceID, d.ProducerServiceID, d.InterfaceID, d.OperationKey,
		marshalJSON(d.UsedFields), string(d.Source), string(d.Status), d.PinnedVersion, d.CallSite,
		d.CallCount, d.LinkedServerSpans, formatTimePtr(d.LastLinkedAt), d.ErrorCount, d.LatencyP50Ms, d.LatencyP95Ms, d.LatencyP99Ms,
		d.Confidence, formatTime(d.FirstSeenAt), formatTime(d.LastSeenAt),
		formatTime(now), formatTime(now), setFields, allowUpdate,
	)
	return scanDependency(row, dep, false)
}

// Join only the endpoints of stored dependencies. Two independent IN
// lists can make SQLite probe the index for every possible service pair.
const liveEndpoints = `
	JOIN services consumer ON consumer.id = d.consumer_service_id AND consumer.deleted_at IS NULL
	JOIN services producer ON producer.id = d.producer_service_id AND producer.deleted_at IS NULL`

func (s *SQLStore) ListDependencies(ctx context.Context, consumerID, producerID string) ([]domain.ServiceDependency, error) {
	var where []string
	var args []any
	if consumerID != "" {
		where = append(where, "consumer_service_id = ?")
		args = append(args, consumerID)
	}
	if producerID != "" {
		where = append(where, "producer_service_id = ?")
		args = append(args, producerID)
	}
	// Project the dependency columns in scan order, then add the peer and
	// interface names so callers need no separate service catalog query.
	q := `SELECT d.*, consumer.name, producer.name, COALESCE(i.name, '')
		FROM (SELECT ` + dependencyColumns + ` FROM service_dependencies) d` + liveEndpoints + `
		LEFT JOIN service_interfaces i ON i.id = d.interface_id AND i.service_id = d.producer_service_id AND i.deleted_at IS NULL`
	if len(where) != 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY CASE WHEN d.source='otlp' THEN d.call_count ELSE 0 END DESC, d.updated_at DESC, d.id"
	return s.queryDependencies(ctx, s.rebind(q), args...)
}

func (s *SQLStore) ListAllDependencies(ctx context.Context) ([]domain.ServiceDependency, error) {
	return s.ListDependencies(ctx, "", "")
}

func (s *SQLStore) queryDependencies(ctx context.Context, q string, args ...any) ([]domain.ServiceDependency, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.ServiceDependency{}
	for rows.Next() {
		var d domain.ServiceDependency
		if err := scanDependency(rows, &d, true); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func scanDependency(row interface{ Scan(...any) error }, dep *domain.ServiceDependency, includeLabels bool) error {
	var d domain.ServiceDependency
	var condition, linked sql.NullString
	var usedFields, source, status, firstSeen, lastSeen, createdAt, updatedAt string
	columns := []any{
		&d.ID, &d.ConsumerServiceID, &d.ProducerServiceID, &d.InterfaceID, &d.OperationKey,
		&usedFields, &source, &status, &d.PinnedVersion, &d.CallSite, &d.CallCount, &d.LinkedServerSpans, &linked, &d.ErrorCount,
		&d.LatencyP50Ms, &d.LatencyP95Ms, &d.LatencyP99Ms, &d.Confidence,
		&firstSeen, &lastSeen, &createdAt, &updatedAt, &condition,
	}
	if includeLabels {
		columns = append(columns, &d.ConsumerServiceName, &d.ProducerServiceName, &d.InterfaceName)
	}
	if err := row.Scan(columns...); err != nil {
		return err
	}
	if condition.Valid {
		var rule domain.ReleaseCondition
		if err := json.Unmarshal([]byte(condition.String), &rule); err != nil || !rule.Valid() || source != string(domain.SourceDeclared) || d.InterfaceID == "" || d.OperationKey == "*" {
			return fmt.Errorf("invalid release condition on dependency %s", d.ID)
		}
		d.ReleaseCondition = &rule
	}
	d.UsedFields = unmarshalJSON(usedFields, []string{})
	d.Source = domain.DependencySource(source)
	d.Status = domain.DependencyStatus(status)
	if linked.Valid {
		at := parseTime(linked.String)
		if !at.IsZero() {
			d.LastLinkedAt = &at
		}
	}
	d.FirstSeenAt = parseTime(firstSeen)
	d.LastSeenAt = parseTime(lastSeen)
	d.CreatedAt = parseTime(createdAt)
	d.UpdatedAt = parseTime(updatedAt)
	*dep = d
	return nil
}

func (s *SQLStore) GetDependency(ctx context.Context, id string) (*domain.ServiceDependency, error) {
	q := "SELECT " + dependencyColumns + " FROM service_dependencies WHERE id = ?"
	if s.dialect == DialectPostgres && s.db != s.pool && !s.snapshot {
		// Telemetry writers do not take the producer lock. Keep the version
		// checked by a conditional delete stable until the transaction ends.
		q += " FOR UPDATE"
	}
	var dep domain.ServiceDependency
	err := scanDependency(s.db.QueryRowContext(ctx, s.rebind(q), id), &dep, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NotFound("dependency", id)
	}
	if err != nil {
		return nil, err
	}
	return &dep, nil
}

func (s *SQLStore) DeleteDependency(ctx context.Context, id string) error {
	q := s.rebind(`DELETE FROM service_dependencies WHERE id = ? AND release_condition IS NULL`)
	res, err := s.db.ExecContext(ctx, q, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if dep, err := s.GetDependency(ctx, id); err == nil && dep.ReleaseCondition != nil {
			return domain.Conflict("RELEASE_CONDITION_ACTIVE", "Remove the consumer release condition before deleting the declaration.")
		} else if err != nil {
			return err
		}
		return domain.NotFound("dependency", id)
	}
	return nil
}

func (s *SQLStore) RecordObservedOperation(ctx context.Context, op *domain.ObservedOperation) error {
	now := time.Now().UTC()
	if op.ID == "" {
		op.ID = uuid.NewString()
	}
	if op.LastSeenAt.IsZero() {
		op.LastSeenAt = now
	}
	if op.FirstSeenAt.IsZero() {
		op.FirstSeenAt = op.LastSeenAt
	}

	q := s.rebind(`INSERT INTO observed_operations
		(id, service_id, protocol, operation_key, call_count, error_count, latency_p50_ms, latency_p95_ms, latency_p99_ms, first_seen_at, last_seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(service_id, protocol, operation_key)
		DO UPDATE SET
			call_count = observed_operations.call_count + excluded.call_count,
			error_count = observed_operations.error_count + excluded.error_count,
			latency_p50_ms = CASE WHEN excluded.last_seen_at >= observed_operations.last_seen_at AND excluded.latency_p50_ms > 0 THEN excluded.latency_p50_ms ELSE observed_operations.latency_p50_ms END,
			latency_p95_ms = CASE WHEN excluded.last_seen_at >= observed_operations.last_seen_at AND excluded.latency_p95_ms > 0 THEN excluded.latency_p95_ms ELSE observed_operations.latency_p95_ms END,
			latency_p99_ms = CASE WHEN excluded.last_seen_at >= observed_operations.last_seen_at AND excluded.latency_p99_ms > 0 THEN excluded.latency_p99_ms ELSE observed_operations.latency_p99_ms END,
			first_seen_at = CASE WHEN excluded.first_seen_at < observed_operations.first_seen_at THEN excluded.first_seen_at ELSE observed_operations.first_seen_at END,
			last_seen_at = CASE WHEN excluded.last_seen_at > observed_operations.last_seen_at THEN excluded.last_seen_at ELSE observed_operations.last_seen_at END`)
	_, err := s.db.ExecContext(ctx, q,
		op.ID, op.ServiceID, string(op.Protocol), op.OperationKey,
		op.CallCount, op.ErrorCount, op.LatencyP50Ms, op.LatencyP95Ms, op.LatencyP99Ms,
		formatTime(op.FirstSeenAt), formatTime(op.LastSeenAt),
	)
	return err
}

func (s *SQLStore) ListObservedOperations(ctx context.Context, serviceID string) ([]domain.ObservedOperation, error) {
	q := s.rebind(`SELECT id, service_id, protocol, operation_key, call_count, error_count, latency_p50_ms, latency_p95_ms, latency_p99_ms, first_seen_at, last_seen_at
		FROM observed_operations WHERE service_id = ? ORDER BY call_count DESC`)
	return s.queryObservedOps(ctx, q, serviceID)
}

func (s *SQLStore) ListAllObservedOperations(ctx context.Context) ([]domain.ObservedOperation, error) {
	q := `SELECT id, service_id, protocol, operation_key, call_count, error_count, latency_p50_ms, latency_p95_ms, latency_p99_ms, first_seen_at, last_seen_at
		FROM observed_operations ORDER BY call_count DESC`
	return s.queryObservedOps(ctx, q)
}

func (s *SQLStore) queryObservedOps(ctx context.Context, q string, args ...any) ([]domain.ObservedOperation, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.ObservedOperation{}
	for rows.Next() {
		var o domain.ObservedOperation
		var proto, firstSeen, lastSeen string
		if err := rows.Scan(
			&o.ID, &o.ServiceID, &proto, &o.OperationKey, &o.CallCount, &o.ErrorCount,
			&o.LatencyP50Ms, &o.LatencyP95Ms, &o.LatencyP99Ms, &firstSeen, &lastSeen,
		); err != nil {
			return nil, err
		}
		o.Protocol = domain.Protocol(proto)
		o.FirstSeenAt = parseTime(firstSeen)
		o.LastSeenAt = parseTime(lastSeen)
		out = append(out, o)
	}
	return out, rows.Err()
}
