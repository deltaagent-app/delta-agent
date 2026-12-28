package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// GrantFolderTrust records that a human trusted repoPath for agentKind inside
// projectID. It returns true when a new row was inserted and false when the
// trust was already remembered.
func (s *Store) GrantFolderTrust(ctx context.Context, projectID, agentKind, repoPath string, at time.Time) (bool, error) {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(agentKind) == "" || strings.TrimSpace(repoPath) == "" {
		return false, errors.New("store: grant folder trust: project, agent kind and repo path are required")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO folder_trust (project_id, agent_kind, repo_path, granted_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (project_id, agent_kind, repo_path) DO NOTHING`,
		projectID, agentKind, repoPath, toMillis(at))
	if err != nil {
		return false, wrapID("grant folder trust", projectID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("grant folder trust", projectID, err)
	}
	return n > 0, nil
}

// HasFolderTrust reports whether projectID has remembered trust for agentKind
// on repoPath.
func (s *Store) HasFolderTrust(ctx context.Context, projectID, agentKind, repoPath string) (bool, error) {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(agentKind) == "" || strings.TrimSpace(repoPath) == "" {
		return false, nil
	}
	var one int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM folder_trust
		WHERE project_id = ? AND agent_kind = ? AND repo_path = ?`,
		projectID, agentKind, repoPath).Scan(&one)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, wrapID("has folder trust", projectID, err)
	}
	return true, nil
}

// DeleteFolderTrust removes remembered trust for projectID, agentKind and
// repoPath. It returns true when a row was deleted.
func (s *Store) DeleteFolderTrust(ctx context.Context, projectID, agentKind, repoPath string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM folder_trust
		WHERE project_id = ? AND agent_kind = ? AND repo_path = ?`,
		projectID, agentKind, repoPath)
	if err != nil {
		return false, wrapID("delete folder trust", projectID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("delete folder trust", projectID, err)
	}
	return n > 0, nil
}
