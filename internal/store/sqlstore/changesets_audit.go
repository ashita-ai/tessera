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
		(id, service_id, title, description, source_ref, commit_sha, status, change_type, proposed_by_team_id, proposed_by_actor,
		 changes, affected_services, force_published, force_reason, created_at, updated_at, resolved_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := s.db.ExecContext(ctx, q,
		cs.ID, cs.ServiceID, cs.Title, cs.Description, cs.SourceRef, cs.CommitSHA, string(cs.Status),
		string(cs.ChangeType), cs.ProposedByTeamID, cs.ProposedByActor,
		marshalJSON(cs.Changes), marshalJSON(cs.AffectedServices),
		force, cs.ForceReason, formatTime(cs.CreatedAt), formatTime(cs.UpdatedAt),
		formatTimePtr(cs.ResolvedAt), formatTimePtr(cs.ExpiresAt),
	)
	return err
}

const changeSetQuery = `SELECT c.id, c.service_id, COALESCE(s.name, ''), c.title, c.description, c.source_ref, c.commit_sha, c.status, c.change_type,
		c.proposed_by_team_id, c.proposed_by_actor, c.changes, c.affected_services,
		c.force_published, c.force_reason, c.created_at, c.updated_at, c.resolved_at, c.expires_at
		FROM changesets c LEFT JOIN services s ON s.id = c.service_id`

func (s *SQLStore) GetChangeSet(ctx context.Context, id string) (*domain.ChangeSet, error) {
	cs, err := scanChangeSet(s.db.QueryRowContext(ctx, s.rebind(changeSetQuery+" WHERE c.id = ?"), id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NotFound("changeset", id)
	}
	return cs, err
}

func scanChangeSet(row interface{ Scan(...any) error }) (*domain.ChangeSet, error) {
	var cs domain.ChangeSet
	var status, changeType, changesJSON, affectedJSON, createdAt, updatedAt string
	var resolvedAt, expiresAt sql.NullString
	var force int
	err := row.Scan(
		&cs.ID, &cs.ServiceID, &cs.ServiceName, &cs.Title, &cs.Description, &cs.SourceRef, &cs.CommitSHA,
		&status, &changeType, &cs.ProposedByTeamID, &cs.ProposedByActor,
		&changesJSON, &affectedJSON, &force, &cs.ForceReason,
		&createdAt, &updatedAt, &resolvedAt, &expiresAt,
	)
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

func (s *SQLStore) consumerColumns() (source, id, required string) {
	if s.dialect == DialectPostgres {
		return `jsonb_array_elements(c.affected_services) AS a(value)`, `a.value ->> 'service_id'`, `COALESCE((a.value ->> 'blocking')::boolean,false)`
	}
	return `json_each(c.affected_services) AS a`, `json_extract(a.value, '$.service_id')`, `COALESCE(json_extract(a.value, '$.blocking'),0)`
}

func (s *SQLStore) participantClause() string {
	source, id, _ := s.consumerColumns()
	return "(c.service_id = ? OR EXISTS (SELECT 1 FROM " + source + " WHERE " + id + " = ?))"
}

// Traverse pending work by immutable creation order. A proposal can close
// between calls, including the last item on the previous page. Keep its
// original position as the cursor even after it leaves the queue.
func (s *SQLStore) ListPendingSummaries(ctx context.Context, f store.PendingFilter) ([]store.PendingSummary, error) {
	if f.Limit <= 0 || (f.IncludeConsumer && f.ServiceID == "") || (f.ServiceID != "" && f.ConsumerID != "") {
		return nil, domain.InvalidInput("invalid pending work filter")
	}
	var scope, extra, members string
	var args []any
	if f.ConsumerID != "" {
		// One immutable impact entry per affected service. Keep proposal
		// bodies, migration steps and other services' responses out of the queue.
		source, id, required := s.consumerColumns()
		members = " CROSS JOIN " + source
		scope = " AND " + id + " = ?"
		extra = ", " + required + `, COALESCE((SELECT response FROM acknowledgments
			WHERE changeset_id=c.id AND consumer_service_id=` + id + `),'')`
		args = []any{f.ConsumerID}
	} else if f.IncludeConsumer {
		scope = " AND " + s.participantClause()
		args = []any{f.ServiceID, f.ServiceID}
	} else if f.ServiceID != "" {
		scope = " AND c.service_id = ?"
		args = []any{f.ServiceID}
	}
	q := `SELECT c.id,c.service_id,COALESCE(s.name,''),COALESCE(s.environment,''),
		CASE WHEN length(c.title)>120 THEN substr(c.title,1,119)||'…' ELSE c.title END,
		c.change_type,CASE WHEN length(c.commit_sha)<=64 THEN c.commit_sha ELSE '' END,c.created_at` + extra +
		` FROM changesets c LEFT JOIN services s ON s.id=c.service_id` + members + ` WHERE c.status='pending'` + scope
	if f.AfterID != "" {
		var created string
		lookup := s.rebind("SELECT c.created_at FROM changesets c" + members + " WHERE c.id=?" + scope)
		err := s.db.QueryRowContext(ctx, lookup, append([]any{f.AfterID}, args...)...).Scan(&created)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.InvalidInput("unknown after_id in this scope. Restart the pending list")
		}
		if err != nil {
			return nil, err
		}
		q += " AND (c.created_at,c.id) < (?,?)"
		args = append(args, created, f.AfterID)
	}
	q += " ORDER BY c.created_at DESC, c.id DESC LIMIT ?"
	rows, err := s.db.QueryContext(ctx, s.rebind(q), append(args, f.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.PendingSummary{}
	for rows.Next() {
		var a store.PendingSummary
		var created string
		dest := []any{&a.ID, &a.ServiceID, &a.Producer, &a.Environment, &a.Title, &a.ChangeType, &a.Commit, &created}
		if f.ConsumerID != "" {
			a.Consumer = &store.PendingConsumer{ServiceID: f.ConsumerID}
			dest = append(dest, &a.Consumer.Required, &a.Consumer.Response)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		a.CreatedAt = parseTime(created)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *SQLStore) ListChangeSets(ctx context.Context, f store.ChangeSetFilter) ([]domain.ChangeSet, error) {
	var where []string
	var args []any
	if f.ServiceID != "" {
		where = append(where, "c.service_id = ?")
		args = append(args, f.ServiceID)
	}
	if f.ParticipantID != "" {
		where = append(where, s.participantClause())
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
	} else if limit > 1000 {
		limit = 1000
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	q := changeSetQuery
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY c.created_at DESC, c.id DESC LIMIT ? OFFSET ?"
	args = append(args, limit, offset)

	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.ChangeSet{}
	for rows.Next() {
		cs, err := scanChangeSet(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *cs)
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
	if p, ok := domain.Caller(ctx); ok {
		ev.Payload["authenticated_by"] = p
		ev.Actor = p.Actor()
		// Publication following the final consent is automatic. Record
		// which credential triggered it without claiming a manual override.
		if ev.Action != "changeset.published" {
			ev.ActorType = p.ActorType()
		}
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
	} else if limit > 1000 {
		limit = 1000
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	q := `SELECT id, entity_type, entity_id, action, actor, actor_type, payload, occurred_at FROM audit_events`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY occurred_at DESC, id DESC LIMIT ? OFFSET ?"
	args = append(args, limit, offset)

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

// Key issuance delegates authority. Commit it together with its provenance,
// including the first credential issued during local bootstrap.
func (s *SQLStore) keyChange(ctx context.Context, fn func(*SQLStore) error) error {
	if s.db != s.pool {
		return fn(s)
	}
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	scoped := *s
	scoped.db = tx
	if p, ok := domain.Caller(ctx); ok {
		if !p.Admin {
			return domain.ErrForbidden
		}
		if err := scoped.checkCredential(ctx, p); err != nil {
			return err
		}
	}
	if err := fn(&scoped); err != nil {
		return err
	}
	return tx.Commit()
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
	return s.keyChange(ctx, func(tx *SQLStore) error {
		_, err := tx.db.ExecContext(ctx, q,
			k.ID, k.KeyHash, k.KeyPrefix, k.Name, k.TeamID, marshalJSON(k.Scopes),
			k.AgentName, k.AgentFramework, formatTime(k.CreatedAt), formatTimePtr(k.ExpiresAt),
		)
		if err != nil {
			return err
		}
		return tx.AppendAuditEvent(ctx, &domain.AuditEvent{
			EntityType: "api_key", EntityID: k.ID, Action: "api_key.created", Actor: "system",
			Payload: map[string]any{"team_id": k.TeamID, "scopes": k.Scopes, "expires_at": k.ExpiresAt, "agent": k.AgentName != "" || k.AgentFramework != ""},
		})
	})
}

// Key assignments and scopes are immutable. Revocation is the only
// credential mutation other than recording its last use.
func (s *SQLStore) checkCredential(ctx context.Context, p domain.Principal) error {
	q := "SELECT expires_at FROM api_keys WHERE id = ? AND team_id = ? AND revoked_at IS NULL"
	if s.dialect == DialectPostgres {
		q += " FOR SHARE"
	}
	var expires sql.NullString
	err := s.db.QueryRowContext(ctx, s.rebind(q), p.KeyID, p.TeamID).Scan(&expires)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrUnauthorized
	}
	if err != nil {
		return err
	}
	if expires.Valid && !time.Now().UTC().Before(parseTime(expires.String)) {
		return domain.ErrUnauthorized
	}
	return nil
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
	q := s.rebind(`UPDATE api_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL RETURNING team_id`)
	return s.keyChange(ctx, func(tx *SQLStore) error {
		var teamID string
		err := tx.db.QueryRowContext(ctx, q, formatTime(time.Now().UTC()), id).Scan(&teamID)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("api_key", id)
		}
		if err != nil {
			return err
		}
		return tx.AppendAuditEvent(ctx, &domain.AuditEvent{
			EntityType: "api_key", EntityID: id, Action: "api_key.revoked", Actor: "system",
			Payload: map[string]any{"team_id": teamID},
		})
	})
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
