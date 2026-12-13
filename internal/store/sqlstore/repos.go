package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/domain"
)

func (s *SQLStore) CreateRepo(ctx context.Context, r *domain.Repo) error {
	now := time.Now().UTC()
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	if r.DefaultBranch == "" {
		r.DefaultBranch = "main"
	}
	if r.SpecPaths == nil {
		r.SpecPaths = []string{}
	}
	if r.PollIntervalSeconds <= 0 {
		r.PollIntervalSeconds = 300
	}
	r.CreatedAt = now
	r.UpdatedAt = now

	syncEnabled := 0
	if r.SyncEnabled {
		syncEnabled = 1
	}
	var summaryJSON any
	if r.LastSyncSummary != nil {
		summaryJSON = marshalJSON(r.LastSyncSummary)
	}

	q := s.rebind(`INSERT INTO repos
		(id, name, git_url, default_branch, owner_team_id, spec_paths, sync_enabled, poll_interval_seconds,
		 last_synced_at, last_synced_commit, last_sync_error, last_sync_summary, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := s.db.ExecContext(ctx, q,
		r.ID, r.Name, r.GitURL, r.DefaultBranch, r.OwnerTeamID,
		marshalJSON(r.SpecPaths), syncEnabled, r.PollIntervalSeconds,
		formatTimePtr(r.LastSyncedAt), r.LastSyncedCommit, r.LastSyncError, summaryJSON,
		formatTime(r.CreatedAt), formatTime(r.UpdatedAt),
	)
	if isUniqueConstraintErr(err) {
		return domain.Conflict("REPO_EXISTS", fmt.Sprintf("repo %q already exists", r.Name))
	}
	return err
}

func (s *SQLStore) GetRepo(ctx context.Context, id string) (*domain.Repo, error) {
	q := s.rebind(`SELECT r.id, r.name, r.git_url, r.default_branch, r.owner_team_id, COALESCE(t.name, ''),
		r.spec_paths, r.sync_enabled, r.poll_interval_seconds, r.last_synced_at, r.last_synced_commit,
		r.last_sync_error, r.last_sync_summary, r.created_at, r.updated_at, r.deleted_at
		FROM repos r LEFT JOIN teams t ON t.id = r.owner_team_id
		WHERE r.id = ? AND r.deleted_at IS NULL`)
	return scanRepoRow(s.db.QueryRowContext(ctx, q, id), id)
}

func scanRepoRow(row *sql.Row, lookup string) (*domain.Repo, error) {
	var r domain.Repo
	var specPaths, createdAt, updatedAt string
	var syncEnabled int
	var lastSyncedAt, lastSyncSummary, deletedAt sql.NullString
	err := row.Scan(
		&r.ID, &r.Name, &r.GitURL, &r.DefaultBranch, &r.OwnerTeamID, &r.OwnerTeamName,
		&specPaths, &syncEnabled, &r.PollIntervalSeconds, &lastSyncedAt, &r.LastSyncedCommit,
		&r.LastSyncError, &lastSyncSummary, &createdAt, &updatedAt, &deletedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NotFound("repo", lookup)
	}
	if err != nil {
		return nil, err
	}
	r.SpecPaths = unmarshalJSON(specPaths, []string{})
	r.SyncEnabled = syncEnabled != 0
	r.LastSyncedAt = parseNullTime(lastSyncedAt)
	if lastSyncSummary.Valid && lastSyncSummary.String != "" && lastSyncSummary.String != "null" {
		r.LastSyncSummary = unmarshalJSON[*domain.SyncReport](lastSyncSummary.String, nil)
	}
	r.CreatedAt = parseTime(createdAt)
	r.UpdatedAt = parseTime(updatedAt)
	r.DeletedAt = parseNullTime(deletedAt)
	return &r, nil
}

func (s *SQLStore) ListRepos(ctx context.Context) ([]domain.Repo, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.id, r.name, r.git_url, r.default_branch, r.owner_team_id, COALESCE(t.name, ''),
		 r.spec_paths, r.sync_enabled, r.poll_interval_seconds, r.last_synced_at, r.last_synced_commit,
		 r.last_sync_error, r.last_sync_summary, r.created_at, r.updated_at, r.deleted_at
		 FROM repos r LEFT JOIN teams t ON t.id = r.owner_team_id
		 WHERE r.deleted_at IS NULL ORDER BY r.name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.Repo{}
	for rows.Next() {
		var r domain.Repo
		var specPaths, createdAt, updatedAt string
		var syncEnabled int
		var lastSyncedAt, lastSyncSummary, deletedAt sql.NullString
		if err := rows.Scan(
			&r.ID, &r.Name, &r.GitURL, &r.DefaultBranch, &r.OwnerTeamID, &r.OwnerTeamName,
			&specPaths, &syncEnabled, &r.PollIntervalSeconds, &lastSyncedAt, &r.LastSyncedCommit,
			&r.LastSyncError, &lastSyncSummary, &createdAt, &updatedAt, &deletedAt,
		); err != nil {
			return nil, err
		}
		r.SpecPaths = unmarshalJSON(specPaths, []string{})
		r.SyncEnabled = syncEnabled != 0
		r.LastSyncedAt = parseNullTime(lastSyncedAt)
		if lastSyncSummary.Valid && lastSyncSummary.String != "" && lastSyncSummary.String != "null" {
			r.LastSyncSummary = unmarshalJSON[*domain.SyncReport](lastSyncSummary.String, nil)
		}
		r.CreatedAt = parseTime(createdAt)
		r.UpdatedAt = parseTime(updatedAt)
		r.DeletedAt = parseNullTime(deletedAt)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLStore) UpdateRepo(ctx context.Context, r *domain.Repo) error {
	r.UpdatedAt = time.Now().UTC()
	if r.DefaultBranch == "" {
		r.DefaultBranch = "main"
	}
	if r.SpecPaths == nil {
		r.SpecPaths = []string{}
	}
	if r.PollIntervalSeconds <= 0 {
		r.PollIntervalSeconds = 300
	}
	syncEnabled := 0
	if r.SyncEnabled {
		syncEnabled = 1
	}
	var summaryJSON any
	if r.LastSyncSummary != nil {
		summaryJSON = marshalJSON(r.LastSyncSummary)
	}

	q := s.rebind(`UPDATE repos
		SET name = ?, git_url = ?, default_branch = ?, owner_team_id = ?, spec_paths = ?,
		    sync_enabled = ?, poll_interval_seconds = ?, last_synced_at = ?, last_synced_commit = ?,
		    last_sync_error = ?, last_sync_summary = ?, updated_at = ?
		WHERE id = ? AND deleted_at IS NULL`)
	res, err := s.db.ExecContext(ctx, q,
		r.Name, r.GitURL, r.DefaultBranch, r.OwnerTeamID, marshalJSON(r.SpecPaths),
		syncEnabled, r.PollIntervalSeconds, formatTimePtr(r.LastSyncedAt), r.LastSyncedCommit,
		r.LastSyncError, summaryJSON, formatTime(r.UpdatedAt), r.ID,
	)
	if isUniqueConstraintErr(err) {
		return domain.Conflict("REPO_EXISTS", fmt.Sprintf("repo %q already exists", r.Name))
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.NotFound("repo", r.ID)
	}
	return nil
}

func (s *SQLStore) DeleteRepo(ctx context.Context, id string) error {
	now := formatTime(time.Now().UTC())
	q := s.rebind(`UPDATE repos SET deleted_at = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL`)
	res, err := s.db.ExecContext(ctx, q, now, now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.NotFound("repo", id)
	}
	return nil
}
