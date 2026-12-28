package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// UpsertRepo remembers a working directory and refreshes its last-used time.
// An empty name preserves the previously stored name.
func (s *Store) UpsertRepo(ctx context.Context, path, name string) error {
	if path == "" {
		return errors.New("store: upsert repo: path is required")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO repo (path, name, last_used_at)
		VALUES (?, ?, MAX(?, COALESCE((SELECT MAX(last_used_at) FROM repo), 0) + 1))
		ON CONFLICT(path) DO UPDATE SET
			name = CASE
				WHEN excluded.name IS NOT NULL AND excluded.name <> '' THEN excluded.name
				ELSE repo.name
			END,
			last_used_at = excluded.last_used_at`,
		path, nullString(name), time.Now().UnixMilli())
	if err != nil {
		return wrapID("upsert repo", path, err)
	}
	return nil
}

// ListRepos returns remembered repositories, most recently used first.
func (s *Store) ListRepos(ctx context.Context) ([]model.Repo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT path, COALESCE(name, ''), COALESCE(last_used_at, 0)
		FROM repo
		ORDER BY last_used_at DESC, path ASC`)
	if err != nil {
		return nil, wrap("list repos", err)
	}
	defer rows.Close()

	repos := make([]model.Repo, 0)
	for rows.Next() {
		var (
			r        model.Repo
			lastUsed int64
		)
		if err := rows.Scan(&r.Path, &r.Name, &lastUsed); err != nil {
			return nil, wrap("list repos", err)
		}
		r.LastUsedAt = fromMillis(lastUsed)
		repos = append(repos, r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list repos", err)
	}
	return repos, nil
}

// RemoveRepo forgets a working directory. Removing a path that is not present
// is not an error.
func (s *Store) RemoveRepo(ctx context.Context, path string) error {
	if path == "" {
		return errors.New("store: remove repo: path is required")
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM repo WHERE path = ?`, path); err != nil {
		return wrapID("remove repo", path, err)
	}
	return nil
}

// GetRepo returns one remembered repository.
func (s *Store) GetRepo(ctx context.Context, path string) (*model.Repo, error) {
	var (
		r        model.Repo
		lastUsed int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT path, COALESCE(name, ''), COALESCE(last_used_at, 0)
		FROM repo
		WHERE path = ?`, path).Scan(&r.Path, &r.Name, &lastUsed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get repo", path, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get repo", path, err)
	}
	r.LastUsedAt = fromMillis(lastUsed)
	return &r, nil
}
