package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func (s *SQLStore) CreateChangeSet(ctx context.Context, cs *domain.ChangeSet) error {
	now := time.Now().UTC()
	if cs.ID == "" {
		cs.ID = uuid.NewString()
	}
	if cs.Status == "" {
		cs.Status = domain.ChangeSetPending
	}
	if cs.Changes == nil {
		cs.Changes = []domain.InterfaceChange{}
	}
	if cs.AffectedServices == nil {
		cs.AffectedServices = []domain.AffectedService{}
	}
	cs.CreatedAt = now
	cs.UpdatedAt = now

	force := 0
	if cs.ForcePublished {
		force = 1
	}

	q := s.rebind(`INSERT INTO changesets
		(id, service_id, title, description, source_ref, status, change_type, proposed_by_team_id, proposed_by_actor,
		 changes, affected_services, force_published, force_reason, created_at, updated_at, resolved_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := s.db.ExecContext(ctx, q,
		cs.ID, cs.ServiceID, cs.Title, cs.Description, cs.SourceRef, string(cs.Status),
		string(cs.ChangeType), cs.ProposedByTeamID, cs.ProposedByActor,
		marshalJSON(cs.Changes), marshalJSON(cs.AffectedServices),
		force, cs.ForceReason, formatTime(cs.CreatedAt), formatTime(cs.UpdatedAt),
		formatTimePtr(cs.ResolvedAt), formatTimePtr(cs.ExpiresAt),
	)
	return err
}

func (s *SQLStore) GetChangeSet(ctx context.Context, id string) (*domain.ChangeSet, error) {
	q := s.rebind(`SELECT c.id, c.service_id, COALESCE(s.name, ''), c.title, c.description, c.source_ref, c.status, c.change_type,
		c.proposed_by_team_id, c.proposed_by_actor, c.changes, c.affected_services,
		c.force_published, c.force_reason, c.created_at, c.updated_at, c.resolved_at, c.expires_at
		FROM changesets c LEFT JOIN services s ON s.id = c.service_id WHERE c.id = ?`)
	var cs domain.ChangeSet
	var status, changeType, changesJSON, affectedJSON, createdAt, updatedAt string
	var resolvedAt, expiresAt sql.NullString
	var force int
	err := s.db.QueryRowContext(ctx, q, id).Scan(
		&cs.ID, &cs.ServiceID, &cs.ServiceName, &cs.Title, &cs.Description, &cs.SourceRef,
		&status, &changeType, &cs.ProposedByTeamID, &cs.ProposedByActor,
		&changesJSON, &affectedJSON, &force, &cs.ForceReason,
		&createdAt, &updatedAt, &resolvedAt, &expiresAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NotFound("changeset", id)
	}
	if err != nil {
		return nil, err
	}
	cs.Status = domain.ChangeSetStatus(status)
	cs.ChangeType = domain.ChangeType(changeType)
	cs.Changes = unmarshalJSON(changesJSON, []domain.InterfaceChange{})
	cs.AffectedServices = unmarshalJSON(affectedJSON, []domain.AffectedService{})
	cs.ForcePublished = force != 0
	cs.CreatedAt = parseTime(createdAt)
	cs.UpdatedAt = parseTime(updatedAt)
	cs.ResolvedAt = parseNullTime(resolvedAt)
	cs.ExpiresAt = parseNullTime(expiresAt)
	return &cs, nil
}

func (s *SQLStore) ListChangeSets(ctx context.Context, f store.ChangeSetFilter) ([]domain.ChangeSet, error) {
	var where []string
	var args []any
	if f.ServiceID != "" {
		where = append(where, "c.service_id = ?")
		args = append(args, f.ServiceID)
	}
	if f.ParticipantID != "" {
		consumer := `EXISTS (SELECT 1 FROM json_each(c.affected_services) AS a WHERE json_extract(a.value, '$.service_id') = ?)`
		if s.dialect == DialectPostgres {
			consumer = `EXISTS (SELECT 1 FROM jsonb_array_elements(c.affected_services) AS a(value) WHERE a.value ->> 'service_id' = ?)`
		}
		where = append(where, "(c.service_id = ? OR "+consumer+")")
		args = append(args, f.ParticipantID, f.ParticipantID)
	}
	if f.Status != "" {
		where = append(where, "c.status = ?")
		args = append(args, string(f.Status))
	}
	if strings.TrimSpace(f.Query) != "" {
		where = append(where, s.reviewSearch())
		pat := searchPattern(f.Query)
		args = append(args, pat, pat, pat)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT c.id, c.service_id, COALESCE(s.name, ''), c.title, c.description, c.source_ref, c.status, c.change_type,
		c.proposed_by_team_id, c.proposed_by_actor, c.changes, c.affected_services,
		c.force_published, c.force_reason, c.created_at, c.updated_at, c.resolved_at, c.expires_at
		FROM changesets c LEFT JOIN services s ON s.id = c.service_id`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY c.created_at DESC, c.id DESC LIMIT ? OFFSET ?"
	args = append(args, limit, f.Offset)

	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.ChangeSet{}
	for rows.Next() {
		var cs domain.ChangeSet
		var status, changeType, changesJSON, affectedJSON, createdAt, updatedAt string
		var resolvedAt, expiresAt sql.NullString
		var force int
		if err := rows.Scan(
			&cs.ID, &cs.ServiceID, &cs.ServiceName, &cs.Title, &cs.Description, &cs.SourceRef,
			&status, &changeType, &cs.ProposedByTeamID, &cs.ProposedByActor,
			&changesJSON, &affectedJSON, &force, &cs.ForceReason,
			&createdAt, &updatedAt, &resolvedAt, &expiresAt,
		); err != nil {
			return nil, err
		}
		cs.Status = domain.ChangeSetStatus(status)
		cs.ChangeType = domain.ChangeType(changeType)
		cs.Changes = unmarshalJSON(changesJSON, []domain.InterfaceChange{})
		cs.AffectedServices = unmarshalJSON(affectedJSON, []domain.AffectedService{})
		cs.ForcePublished = force != 0
		cs.CreatedAt = parseTime(createdAt)
		cs.UpdatedAt = parseTime(updatedAt)
		cs.ResolvedAt = parseNullTime(resolvedAt)
		cs.ExpiresAt = parseNullTime(expiresAt)
		out = append(out, cs)
	}
	return out, rows.Err()
}

func (s *SQLStore) UpdateChangeSet(ctx context.Context, cs *domain.ChangeSet) error {
	cs.UpdatedAt = time.Now().UTC()
	force := 0
	if cs.ForcePublished {
		force = 1
	}
	q := s.rebind(`UPDATE changesets
		SET status = ?, changes = ?, affected_services = ?, force_published = ?, force_reason = ?, updated_at = ?, resolved_at = ?
		WHERE id = ?`)
	res, err := s.db.ExecContext(ctx, q,
		string(cs.Status), marshalJSON(cs.Changes), marshalJSON(cs.AffectedServices),
		force, cs.ForceReason, formatTime(cs.UpdatedAt), formatTimePtr(cs.ResolvedAt), cs.ID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.NotFound("changeset", cs.ID)
	}
	return nil
}

func (s *SQLStore) UpsertAcknowledgment(ctx context.Context, ack *domain.Acknowledgment) error {
	if ack.ID == "" {
		ack.ID = uuid.NewString()
	}
	if ack.RespondedAt.IsZero() {
		ack.RespondedAt = time.Now().UTC()
	}
	q := s.rebind(`INSERT INTO acknowledgments
		(id, changeset_id, consumer_service_id, consumer_team_id, response, actor, migration_deadline, notes, responded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(changeset_id, consumer_service_id)
		DO UPDATE SET
			id = excluded.id,
			consumer_team_id = excluded.consumer_team_id,
			response = excluded.response,
			actor = excluded.actor,
			migration_deadline = excluded.migration_deadline,
			notes = excluded.notes,
			responded_at = excluded.responded_at`)
	_, err := s.db.ExecContext(ctx, q,
		ack.ID, ack.ChangeSetID, ack.ConsumerServiceID, ack.ConsumerTeamID,
		string(ack.Response), ack.Actor, formatTimePtr(ack.MigrationDeadline),
		ack.Notes, formatTime(ack.RespondedAt),
	)
	return err
}

func (s *SQLStore) ListAcknowledgments(ctx context.Context, changeSetID string) ([]domain.Acknowledgment, error) {
	q := s.rebind(`SELECT id, changeset_id, consumer_service_id, consumer_team_id, response, actor, migration_deadline, notes, responded_at
		FROM acknowledgments WHERE changeset_id = ? ORDER BY responded_at ASC`)
	rows, err := s.db.QueryContext(ctx, q, changeSetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.Acknowledgment{}
	for rows.Next() {
		var a domain.Acknowledgment
		var resp, respondedAt string
		var deadline sql.NullString
		if err := rows.Scan(
			&a.ID, &a.ChangeSetID, &a.ConsumerServiceID, &a.ConsumerTeamID,
			&resp, &a.Actor, &deadline, &a.Notes, &respondedAt,
		); err != nil {
			return nil, err
		}
		a.Response = domain.AckResponse(resp)
		a.MigrationDeadline = parseNullTime(deadline)
		a.RespondedAt = parseTime(respondedAt)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *SQLStore) AppendAuditEvent(ctx context.Context, ev *domain.AuditEvent) error {
	if ev.ID == "" {
		ev.ID = uuid.NewString()
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now().UTC()
	}
	if ev.ActorType == "" {
		ev.ActorType = "system"
	}
	if ev.Payload == nil {
		ev.Payload = map[string]any{}
	}
	q := s.rebind(`INSERT INTO audit_events (id, entity_type, entity_id, action, actor, actor_type, payload, occurred_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := s.db.ExecContext(ctx, q,
		ev.ID, ev.EntityType, ev.EntityID, ev.Action, ev.Actor, ev.ActorType,
		marshalJSON(ev.Payload), formatTime(ev.OccurredAt),
	)
	return err
}

func (s *SQLStore) ListAuditEvents(ctx context.Context, f store.AuditFilter) ([]domain.AuditEvent, error) {
	var where []string
	var args []any
	if f.EntityType != "" {
		where = append(where, "entity_type = ?")
		args = append(args, f.EntityType)
	}
	if f.EntityID != "" {
		where = append(where, "entity_id = ?")
		args = append(args, f.EntityID)
	}
	if f.Action != "" {
		where = append(where, "action = ?")
		args = append(args, f.Action)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT id, entity_type, entity_id, action, actor, actor_type, payload, occurred_at FROM audit_events`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY occurred_at DESC, id DESC LIMIT ? OFFSET ?"
	args = append(args, limit, f.Offset)

	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.AuditEvent{}
	for rows.Next() {
		var ev domain.AuditEvent
		var payload, occurredAt string
		if err := rows.Scan(
			&ev.ID, &ev.EntityType, &ev.EntityID, &ev.Action, &ev.Actor, &ev.ActorType, &payload, &occurredAt,
		); err != nil {
			return nil, err
		}
		ev.Payload = unmarshalJSON(payload, map[string]any{})
		ev.OccurredAt = parseTime(occurredAt)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *SQLStore) CreateAPIKey(ctx context.Context, k *domain.APIKey) error {
	if k.ID == "" {
		k.ID = uuid.NewString()
	}
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now().UTC()
	}
	if len(k.Scopes) == 0 {
		k.Scopes = []string{"read"}
	}
	q := s.rebind(`INSERT INTO api_keys (id, key_hash, key_prefix, name, team_id, scopes, agent_name, agent_framework, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := s.db.ExecContext(ctx, q,
		k.ID, k.KeyHash, k.KeyPrefix, k.Name, k.TeamID, marshalJSON(k.Scopes),
		k.AgentName, k.AgentFramework, formatTime(k.CreatedAt), formatTimePtr(k.ExpiresAt),
	)
	return err
}

func (s *SQLStore) GetAPIKeyByHash(ctx context.Context, keyHash string) (*domain.APIKey, error) {
	q := s.rebind(`SELECT id, key_hash, key_prefix, name, team_id, scopes, agent_name, agent_framework, created_at, expires_at, last_used_at, revoked_at
		FROM api_keys WHERE key_hash = ?`)
	var k domain.APIKey
	var scopes, createdAt string
	var expiresAt, lastUsedAt, revokedAt sql.NullString
	err := s.db.QueryRowContext(ctx, q, keyHash).Scan(
		&k.ID, &k.KeyHash, &k.KeyPrefix, &k.Name, &k.TeamID, &scopes,
		&k.AgentName, &k.AgentFramework, &createdAt, &expiresAt, &lastUsedAt, &revokedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	k.Scopes = unmarshalJSON(scopes, []string{})
	k.CreatedAt = parseTime(createdAt)
	k.ExpiresAt = parseNullTime(expiresAt)
	k.LastUsedAt = parseNullTime(lastUsedAt)
	k.RevokedAt = parseNullTime(revokedAt)
	return &k, nil
}

func (s *SQLStore) ListAPIKeys(ctx context.Context, teamID string) ([]domain.APIKey, error) {
	q := `SELECT id, key_hash, key_prefix, name, team_id, scopes, agent_name, agent_framework, created_at, expires_at, last_used_at, revoked_at FROM api_keys`
	var args []any
	if teamID != "" {
		q += " WHERE team_id = ?"
		args = append(args, teamID)
	}
	q += " ORDER BY created_at DESC"
	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.APIKey{}
	for rows.Next() {
		var k domain.APIKey
		var scopes, createdAt string
		var expiresAt, lastUsedAt, revokedAt sql.NullString
		if err := rows.Scan(
			&k.ID, &k.KeyHash, &k.KeyPrefix, &k.Name, &k.TeamID, &scopes,
			&k.AgentName, &k.AgentFramework, &createdAt, &expiresAt, &lastUsedAt, &revokedAt,
		); err != nil {
			return nil, err
		}
		k.Scopes = unmarshalJSON(scopes, []string{})
		k.CreatedAt = parseTime(createdAt)
		k.ExpiresAt = parseNullTime(expiresAt)
		k.LastUsedAt = parseNullTime(lastUsedAt)
		k.RevokedAt = parseNullTime(revokedAt)
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *SQLStore) RevokeAPIKey(ctx context.Context, id string) error {
	q := s.rebind(`UPDATE api_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`)
	res, err := s.db.ExecContext(ctx, q, formatTime(time.Now().UTC()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.NotFound("api_key", id)
	}
	return nil
}

func (s *SQLStore) TouchAPIKey(ctx context.Context, id string, at time.Time) error {
	q := s.rebind(`UPDATE api_keys SET last_used_at = ? WHERE id = ?`)
	_, err := s.db.ExecContext(ctx, q, formatTime(at), id)
	return err
}

func (s *SQLStore) CreateWebhook(ctx context.Context, w *domain.WebhookConfig) error {
	now := time.Now().UTC()
	if w.ID == "" {
		w.ID = uuid.NewString()
	}
	if w.Kind == "" {
		w.Kind = "webhook"
	}
	if len(w.Events) == 0 {
		w.Events = []string{"changeset.created", "changeset.resolved", "contract.published", "contract.force_published"}
	}
	w.CreatedAt = now
	w.UpdatedAt = now
	enabled := 0
	if w.Enabled {
		enabled = 1
	}
	q := s.rebind(`INSERT INTO webhooks (id, team_id, kind, url, secret, events, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := s.db.ExecContext(ctx, q,
		w.ID, w.TeamID, w.Kind, w.URL, w.Secret, marshalJSON(w.Events), enabled,
		formatTime(w.CreatedAt), formatTime(w.UpdatedAt),
	)
	return err
}

func (s *SQLStore) ListWebhooks(ctx context.Context, teamID string) ([]domain.WebhookConfig, error) {
	q := `SELECT id, team_id, kind, url, secret, events, enabled, created_at, updated_at FROM webhooks`
	var args []any
	if teamID != "" {
		q += " WHERE (team_id = ? OR team_id = '')"
		args = append(args, teamID)
	}
	q += " ORDER BY created_at DESC"
	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.WebhookConfig{}
	for rows.Next() {
		var w domain.WebhookConfig
		var events, createdAt, updatedAt string
		var enabled int
		if err := rows.Scan(
			&w.ID, &w.TeamID, &w.Kind, &w.URL, &w.Secret, &events, &enabled, &createdAt, &updatedAt,
		); err != nil {
			return nil, err
		}
		w.Events = unmarshalJSON(events, []string{})
		w.Enabled = enabled != 0
		w.CreatedAt = parseTime(createdAt)
		w.UpdatedAt = parseTime(updatedAt)
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *SQLStore) DeleteWebhook(ctx context.Context, id string) error {
	q := s.rebind(`DELETE FROM webhooks WHERE id = ?`)
	res, err := s.db.ExecContext(ctx, q, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.NotFound("webhook", fmt.Sprintf("%s", id))
	}
	return nil
}
