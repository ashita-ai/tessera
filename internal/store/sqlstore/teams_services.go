package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func (s *SQLStore) CreateTeam(ctx context.Context, t *domain.Team) error {
	now := time.Now().UTC()
	if t.ID == "" {
		t.ID = uuid.NewString()
	}
	if t.Slug == "" {
		t.Slug = slugify(t.Name)
	}
	t.CreatedAt = now
	t.UpdatedAt = now
	if t.Metadata == nil {
		t.Metadata = map[string]any{}
	}

	q := s.rebind(`INSERT INTO teams (id, name, slug, slack_channel, slack_webhook_url, metadata, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := s.db.ExecContext(ctx, q,
		t.ID, t.Name, t.Slug, t.SlackChannel, t.SlackWebhookURL,
		marshalJSON(t.Metadata), formatTime(t.CreatedAt), formatTime(t.UpdatedAt),
	)
	if isUniqueConstraintErr(err) {
		return domain.Conflict("TEAM_EXISTS", fmt.Sprintf("team %q already exists", t.Slug))
	}
	return err
}

func (s *SQLStore) GetTeam(ctx context.Context, id string) (*domain.Team, error) {
	q := s.rebind(`SELECT id, name, slug, slack_channel, slack_webhook_url, metadata, created_at, updated_at, deleted_at
		FROM teams WHERE id = ? AND deleted_at IS NULL`)
	return scanTeam(s.db.QueryRowContext(ctx, q, id), id)
}

func (s *SQLStore) GetTeamBySlug(ctx context.Context, slug string) (*domain.Team, error) {
	q := s.rebind(`SELECT id, name, slug, slack_channel, slack_webhook_url, metadata, created_at, updated_at, deleted_at
		FROM teams WHERE slug = ? AND deleted_at IS NULL`)
	return scanTeam(s.db.QueryRowContext(ctx, q, slug), slug)
}

func scanTeam(row *sql.Row, lookup string) (*domain.Team, error) {
	var t domain.Team
	var meta, createdAt, updatedAt string
	var deletedAt sql.NullString
	err := row.Scan(&t.ID, &t.Name, &t.Slug, &t.SlackChannel, &t.SlackWebhookURL, &meta, &createdAt, &updatedAt, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NotFound("team", lookup)
	}
	if err != nil {
		return nil, err
	}
	t.Metadata = unmarshalJSON(meta, map[string]any{})
	t.CreatedAt = parseTime(createdAt)
	t.UpdatedAt = parseTime(updatedAt)
	t.DeletedAt = parseNullTime(deletedAt)
	return &t, nil
}

func (s *SQLStore) ListTeams(ctx context.Context) ([]domain.Team, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, slug, slack_channel, slack_webhook_url, metadata, created_at, updated_at, deleted_at
		 FROM teams WHERE deleted_at IS NULL ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.Team{}
	for rows.Next() {
		var t domain.Team
		var meta, createdAt, updatedAt string
		var deletedAt sql.NullString
		if err := rows.Scan(&t.ID, &t.Name, &t.Slug, &t.SlackChannel, &t.SlackWebhookURL, &meta, &createdAt, &updatedAt, &deletedAt); err != nil {
			return nil, err
		}
		t.Metadata = unmarshalJSON(meta, map[string]any{})
		t.CreatedAt = parseTime(createdAt)
		t.UpdatedAt = parseTime(updatedAt)
		t.DeletedAt = parseNullTime(deletedAt)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *SQLStore) UpdateTeam(ctx context.Context, t *domain.Team) error {
	t.UpdatedAt = time.Now().UTC()
	if t.Metadata == nil {
		t.Metadata = map[string]any{}
	}
	q := s.rebind(`UPDATE teams SET name = ?, slack_channel = ?, slack_webhook_url = ?, metadata = ?, updated_at = ?
		WHERE id = ? AND deleted_at IS NULL`)
	res, err := s.db.ExecContext(ctx, q,
		t.Name, t.SlackChannel, t.SlackWebhookURL, marshalJSON(t.Metadata), formatTime(t.UpdatedAt), t.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.NotFound("team", t.ID)
	}
	return nil
}

func (s *SQLStore) CreateService(ctx context.Context, svc *domain.Service) error {
	now := time.Now().UTC()
	if svc.ID == "" {
		svc.ID = uuid.NewString()
	}
	if svc.Environment == "" {
		svc.Environment = "production"
	}
	if svc.Kind == "" {
		svc.Kind = domain.NodeService
	}
	if svc.OTelServiceName == "" {
		svc.OTelServiceName = svc.Name
	}
	if svc.Tier == "" {
		svc.Tier = domain.TierStandard
	}
	if svc.Tags == nil {
		svc.Tags = []string{}
	}
	if svc.Metadata == nil {
		svc.Metadata = map[string]any{}
	}
	svc.CreatedAt = now
	svc.UpdatedAt = now

	var needsJSON any
	if svc.RuntimeNeeds != nil {
		needsJSON = marshalJSON(svc.RuntimeNeeds)
	}

	q := s.rebind(`INSERT INTO services
		(id, name, display_name, description, environment, owner_team_id, kind, language, runtime_needs, repo_url, repo_path, otel_service_name, tier, tags, metadata, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := s.db.ExecContext(ctx, q,
		svc.ID, svc.Name, svc.DisplayName, svc.Description, svc.Environment,
		svc.OwnerTeamID, string(svc.Kind), svc.Language, needsJSON,
		svc.RepoURL, svc.RepoPath, svc.OTelServiceName,
		string(svc.Tier), marshalJSON(svc.Tags), marshalJSON(svc.Metadata),
		formatTime(svc.CreatedAt), formatTime(svc.UpdatedAt),
	)
	if isUniqueConstraintErr(err) {
		return domain.Conflict("SERVICE_EXISTS", fmt.Sprintf("service %q already exists in %q", svc.Name, svc.Environment))
	}
	return err
}

func (s *SQLStore) GetService(ctx context.Context, id string) (*domain.Service, error) {
	q := s.rebind(`SELECT s.id, s.name, s.display_name, s.description, s.environment, s.owner_team_id, COALESCE(t.name, ''),
		s.kind, s.language, s.runtime_needs, s.repo_url, s.repo_path, s.otel_service_name, s.tier, s.tags, s.metadata, s.created_at, s.updated_at, s.deleted_at
		FROM services s LEFT JOIN teams t ON t.id = s.owner_team_id
		WHERE s.id = ? AND s.deleted_at IS NULL`)
	if s.dialect == DialectPostgres && s.db != s.pool && !s.snapshot {
		// A review relies on the owner of every affected consumer through
		// commit. Reciprocal producers may already hold opposite write locks,
		// so never wait on a second service row. SQLite has one writer.
		q += " FOR SHARE OF s NOWAIT"
	}
	svc, err := scanServiceRow(s.db.QueryRowContext(ctx, q, id), id)
	var lockErr *pgconn.PgError
	if errors.As(err, &lockErr) && lockErr.Code == "55P03" {
		return nil, domain.Conflict("SERVICE_BUSY", "An affected service is being updated. Retry after the other update finishes.")
	}
	return svc, err
}

func (s *SQLStore) GetServiceByName(ctx context.Context, name, env string) (*domain.Service, error) {
	if env == "" {
		env = "production"
	}
	q := s.rebind(`SELECT s.id, s.name, s.display_name, s.description, s.environment, s.owner_team_id, COALESCE(t.name, ''),
		s.kind, s.language, s.runtime_needs, s.repo_url, s.repo_path, s.otel_service_name, s.tier, s.tags, s.metadata, s.created_at, s.updated_at, s.deleted_at
		FROM services s LEFT JOIN teams t ON t.id = s.owner_team_id
		WHERE s.name = ? AND s.environment = ? AND s.deleted_at IS NULL`)
	return scanServiceRow(s.db.QueryRowContext(ctx, q, name, env), name)
}

func (s *SQLStore) GetServiceByOTelName(ctx context.Context, otelName string) (*domain.Service, error) {
	q := s.rebind(`SELECT s.id, s.name, s.display_name, s.description, s.environment, s.owner_team_id, COALESCE(t.name, ''),
		s.kind, s.language, s.runtime_needs, s.repo_url, s.repo_path, s.otel_service_name, s.tier, s.tags, s.metadata, s.created_at, s.updated_at, s.deleted_at
		FROM services s LEFT JOIN teams t ON t.id = s.owner_team_id
		WHERE (s.otel_service_name = ? OR s.name = ?) AND s.deleted_at IS NULL
		ORDER BY CASE WHEN s.otel_service_name = ? THEN 0 ELSE 1 END
		LIMIT 1`)
	return scanServiceRow(s.db.QueryRowContext(ctx, q, otelName, otelName, otelName), otelName)
}

func scanServiceRow(row *sql.Row, lookup string) (*domain.Service, error) {
	var svc domain.Service
	var kind, tier, tags, meta, createdAt, updatedAt string
	var runtimeNeeds, deletedAt sql.NullString
	err := row.Scan(
		&svc.ID, &svc.Name, &svc.DisplayName, &svc.Description, &svc.Environment,
		&svc.OwnerTeamID, &svc.OwnerTeamName, &kind, &svc.Language, &runtimeNeeds,
		&svc.RepoURL, &svc.RepoPath,
		&svc.OTelServiceName, &tier, &tags, &meta, &createdAt, &updatedAt, &deletedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NotFound("service", lookup)
	}
	if err != nil {
		return nil, err
	}
	if kind == "" {
		svc.Kind = domain.NodeService
	} else {
		svc.Kind = domain.NodeKind(kind)
	}
	if runtimeNeeds.Valid && runtimeNeeds.String != "" && runtimeNeeds.String != "null" {
		svc.RuntimeNeeds = unmarshalJSON[*domain.RuntimeNeeds](runtimeNeeds.String, nil)
	}
	svc.Tier = domain.ServiceTier(tier)
	svc.Tags = unmarshalJSON(tags, []string{})
	svc.Metadata = unmarshalJSON(meta, map[string]any{})
	svc.CreatedAt = parseTime(createdAt)
	svc.UpdatedAt = parseTime(updatedAt)
	svc.DeletedAt = parseNullTime(deletedAt)
	return &svc, nil
}

func (s *SQLStore) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.Service, error) {
	var where []string
	var args []any
	where = append(where, "s.deleted_at IS NULL")
	if f.TeamID != "" {
		where = append(where, "s.owner_team_id = ?")
		args = append(args, f.TeamID)
	}
	if f.Environment != "" {
		where = append(where, "s.environment = ?")
		args = append(args, f.Environment)
	}
	if f.Query != "" {
		where = append(where, `LOWER(s.id || ' ' || s.name || ' ' || s.display_name || ' ' || s.description || ' ' || s.otel_service_name || ' ' || COALESCE(t.name,'')) LIKE ? ESCAPE '!'`)
		args = append(args, searchPattern(f.Query))
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	} else if limit > 1000 {
		limit = 1000
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	q := fmt.Sprintf(`SELECT s.id, s.name, s.display_name, s.description, s.environment, s.owner_team_id, COALESCE(t.name, ''),
		s.kind, s.language, s.runtime_needs, s.repo_url, s.repo_path, s.otel_service_name, s.tier, s.tags, s.metadata, s.created_at, s.updated_at, s.deleted_at
		FROM services s LEFT JOIN teams t ON t.id = s.owner_team_id
		WHERE %s ORDER BY s.name ASC, s.id ASC LIMIT ? OFFSET ?`, strings.Join(where, " AND "))
	args = append(args, limit, offset)

	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.Service{}
	for rows.Next() {
		var svc domain.Service
		var kind, tier, tags, meta, createdAt, updatedAt string
		var runtimeNeeds, deletedAt sql.NullString
		if err := rows.Scan(
			&svc.ID, &svc.Name, &svc.DisplayName, &svc.Description, &svc.Environment,
			&svc.OwnerTeamID, &svc.OwnerTeamName, &kind, &svc.Language, &runtimeNeeds,
			&svc.RepoURL, &svc.RepoPath,
			&svc.OTelServiceName, &tier, &tags, &meta, &createdAt, &updatedAt, &deletedAt,
		); err != nil {
			return nil, err
		}
		if kind == "" {
			svc.Kind = domain.NodeService
		} else {
			svc.Kind = domain.NodeKind(kind)
		}
		if runtimeNeeds.Valid && runtimeNeeds.String != "" && runtimeNeeds.String != "null" {
			svc.RuntimeNeeds = unmarshalJSON[*domain.RuntimeNeeds](runtimeNeeds.String, nil)
		}
		svc.Tier = domain.ServiceTier(tier)
		svc.Tags = unmarshalJSON(tags, []string{})
		svc.Metadata = unmarshalJSON(meta, map[string]any{})
		svc.CreatedAt = parseTime(createdAt)
		svc.UpdatedAt = parseTime(updatedAt)
		svc.DeletedAt = parseNullTime(deletedAt)
		out = append(out, svc)
	}
	return out, rows.Err()
}

func (s *SQLStore) UpdateService(ctx context.Context, svc *domain.Service) error {
	expected := svc.UpdatedAt
	now := time.Now().UTC()
	if !now.After(expected) {
		now = expected.Add(time.Nanosecond)
	}
	if svc.Kind == "" {
		svc.Kind = domain.NodeService
	}
	if svc.Tags == nil {
		svc.Tags = []string{}
	}
	if svc.Metadata == nil {
		svc.Metadata = map[string]any{}
	}
	var needsJSON any
	if svc.RuntimeNeeds != nil {
		needsJSON = marshalJSON(svc.RuntimeNeeds)
	}
	q := `UPDATE services
		SET display_name = ?, description = ?, owner_team_id = ?, kind = ?, language = ?, runtime_needs = ?,
		    repo_url = ?, repo_path = ?, otel_service_name = ?, tier = ?, tags = ?, metadata = ?, updated_at = ?
		WHERE id = ? AND deleted_at IS NULL`
	args := []any{
		svc.DisplayName, svc.Description, svc.OwnerTeamID, string(svc.Kind), svc.Language, needsJSON,
		svc.RepoURL, svc.RepoPath, svc.OTelServiceName, string(svc.Tier), marshalJSON(svc.Tags), marshalJSON(svc.Metadata),
		formatTime(now), svc.ID,
	}
	// A background refresh can hold a snapshot across an ownership change.
	// Match both timestamp encodings used by existing databases.
	if !expected.IsZero() {
		q += " AND updated_at IN (?, ?)"
		args = append(args, formatTime(expected), expected.UTC().Format(time.RFC3339Nano))
	}
	res, err := s.db.ExecContext(ctx, s.rebind(q), args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := s.GetService(ctx, svc.ID); err != nil {
			return err
		}
		return domain.Conflict("SERVICE_STALE", "This service changed since it was loaded. Reload the current service and retry your update.")
	}
	svc.UpdatedAt = now
	return nil
}

func (s *SQLStore) DeleteService(ctx context.Context, id string) error {
	now := formatTime(time.Now().UTC())
	exec := s.db
	var tx *sql.Tx
	if s.db == s.pool {
		var err error
		tx, err = s.pool.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		exec = tx
	}
	q := s.rebind(`UPDATE services SET deleted_at = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL`)
	res, err := exec.ExecContext(ctx, q, now, now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.NotFound("service", id)
	}
	if _, err := exec.ExecContext(ctx, s.rebind(`DELETE FROM service_endpoints WHERE service_id = ?`), id); err != nil {
		return err
	}
	if _, err := exec.ExecContext(ctx, s.rebind(`DELETE FROM outbound_calls WHERE consumer_service_id = ?`), id); err != nil {
		return err
	}
	if tx != nil {
		return tx.Commit()
	}
	return nil
}

func (s *SQLStore) CreateInterface(ctx context.Context, iface *domain.ServiceInterface) error {
	now := time.Now().UTC()
	if iface.ID == "" {
		iface.ID = uuid.NewString()
	}
	if iface.CompatibilityMode == "" {
		iface.CompatibilityMode = domain.CompatBackward
	}
	if iface.SemverMode == "" {
		iface.SemverMode = domain.SemverAuto
	}
	iface.CreatedAt = now
	iface.UpdatedAt = now

	q := s.rebind(`INSERT INTO service_interfaces
		(id, service_id, name, protocol, description, compatibility_mode, semver_mode, base_path, active_contract_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := s.db.ExecContext(ctx, q,
		iface.ID, iface.ServiceID, iface.Name, string(iface.Protocol), iface.Description,
		string(iface.CompatibilityMode), string(iface.SemverMode), iface.BasePath,
		iface.ActiveContractID, formatTime(iface.CreatedAt), formatTime(iface.UpdatedAt),
	)
	if isUniqueConstraintErr(err) {
		return domain.Conflict("INTERFACE_EXISTS", fmt.Sprintf("interface %q already exists on service", iface.Name))
	}
	return err
}

func (s *SQLStore) GetInterface(ctx context.Context, id string) (*domain.ServiceInterface, error) {
	q := s.rebind(`SELECT id, service_id, name, protocol, description, compatibility_mode, semver_mode, base_path, active_contract_id, created_at, updated_at, deleted_at
		FROM service_interfaces WHERE id = ? AND deleted_at IS NULL`)
	return scanInterfaceRow(s.db.QueryRowContext(ctx, q, id), id)
}

func (s *SQLStore) GetInterfaceByName(ctx context.Context, serviceID, name string) (*domain.ServiceInterface, error) {
	q := s.rebind(`SELECT id, service_id, name, protocol, description, compatibility_mode, semver_mode, base_path, active_contract_id, created_at, updated_at, deleted_at
		FROM service_interfaces WHERE service_id = ? AND name = ? AND deleted_at IS NULL`)
	return scanInterfaceRow(s.db.QueryRowContext(ctx, q, serviceID, name), name)
}

func scanInterfaceRow(row *sql.Row, lookup string) (*domain.ServiceInterface, error) {
	var iface domain.ServiceInterface
	var proto, compat, semver, createdAt, updatedAt string
	var deletedAt sql.NullString
	err := row.Scan(
		&iface.ID, &iface.ServiceID, &iface.Name, &proto, &iface.Description,
		&compat, &semver, &iface.BasePath, &iface.ActiveContractID, &createdAt, &updatedAt, &deletedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NotFound("interface", lookup)
	}
	if err != nil {
		return nil, err
	}
	iface.Protocol = domain.Protocol(proto)
	iface.CompatibilityMode = domain.CompatibilityMode(compat)
	iface.SemverMode = domain.SemverMode(semver)
	iface.CreatedAt = parseTime(createdAt)
	iface.UpdatedAt = parseTime(updatedAt)
	iface.DeletedAt = parseNullTime(deletedAt)
	return &iface, nil
}

func (s *SQLStore) ListInterfacesByService(ctx context.Context, serviceID string) ([]domain.ServiceInterface, error) {
	q := s.rebind(`SELECT id, service_id, name, protocol, description, compatibility_mode, semver_mode, base_path, active_contract_id, created_at, updated_at, deleted_at
		FROM service_interfaces WHERE service_id = ? AND deleted_at IS NULL ORDER BY name ASC`)
	rows, err := s.db.QueryContext(ctx, q, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.ServiceInterface{}
	for rows.Next() {
		var iface domain.ServiceInterface
		var proto, compat, semver, createdAt, updatedAt string
		var deletedAt sql.NullString
		if err := rows.Scan(
			&iface.ID, &iface.ServiceID, &iface.Name, &proto, &iface.Description,
			&compat, &semver, &iface.BasePath, &iface.ActiveContractID, &createdAt, &updatedAt, &deletedAt,
		); err != nil {
			return nil, err
		}
		iface.Protocol = domain.Protocol(proto)
		iface.CompatibilityMode = domain.CompatibilityMode(compat)
		iface.SemverMode = domain.SemverMode(semver)
		iface.CreatedAt = parseTime(createdAt)
		iface.UpdatedAt = parseTime(updatedAt)
		iface.DeletedAt = parseNullTime(deletedAt)
		out = append(out, iface)
	}
	return out, rows.Err()
}

func (s *SQLStore) UpdateInterface(ctx context.Context, iface *domain.ServiceInterface) error {
	iface.UpdatedAt = time.Now().UTC()
	q := s.rebind(`UPDATE service_interfaces
		SET description = ?, compatibility_mode = ?, semver_mode = ?, base_path = ?, active_contract_id = ?, updated_at = ?
		WHERE id = ? AND deleted_at IS NULL`)
	res, err := s.db.ExecContext(ctx, q,
		iface.Description, string(iface.CompatibilityMode), string(iface.SemverMode),
		iface.BasePath, iface.ActiveContractID, formatTime(iface.UpdatedAt), iface.ID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.NotFound("interface", iface.ID)
	}
	return nil
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}
