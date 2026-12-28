package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const templateColumns = `id, name, prompt, COALESCE(repo_path, ''),
	COALESCE(agent_kind, ''), worktree, created_at, updated_at,
	COALESCE(project_id, ''), COALESCE(agent_model, ''),
	COALESCE(agent_effort, ''), COALESCE(agent_account, ''),
	COALESCE(permission_mode, '')`

// CreateTemplate inserts a reusable task preset. A missing id is generated;
// CreatedAt/UpdatedAt default to now.
func (s *Store) CreateTemplate(ctx context.Context, t model.Template) (*model.Template, error) {
	if t.ID == "" {
		id, err := newID("tpl")
		if err != nil {
			return nil, wrap("create template", err)
		}
		t.ID = id
	}
	if t.Name == "" {
		return nil, errors.New("store: create template: name is required")
	}
	if t.Prompt == "" {
		return nil, errors.New("store: create template: prompt is required")
	}
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	if t.UpdatedAt.IsZero() {
		t.UpdatedAt = t.CreatedAt
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO template (id, name, prompt, repo_path, agent_kind, worktree,
		                      created_at, updated_at, project_id,
		                      agent_model, agent_effort, agent_account,
		                      permission_mode)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, t.Prompt, nullString(t.RepoPath), nullString(t.AgentKind),
		boolInt(t.Worktree), toMillis(t.CreatedAt), toMillis(t.UpdatedAt),
		nullString(t.ProjectID), nullString(t.AgentModel), nullString(t.AgentEffort),
		nullString(t.AgentAccount), nullString(t.PermissionMode))
	if err != nil {
		return nil, wrapID("create template", t.ID, err)
	}
	return &t, nil
}

// GetTemplate returns one template.
func (s *Store) GetTemplate(ctx context.Context, id string) (*model.Template, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+templateColumns+` FROM template WHERE id = ?`, id)
	t, err := scanTemplate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get template", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get template", id, err)
	}
	return t, nil
}

// ListTemplates returns templates ordered by name, id, scoped to one project
// when projectID is non-empty.
func (s *Store) ListTemplates(ctx context.Context, projectID string) ([]model.Template, error) {
	return listTemplates(ctx, s.db, projectID)
}

func listTemplates(ctx context.Context, q sqlQueryer, projectID string) ([]model.Template, error) {
	query := `SELECT ` + templateColumns + ` FROM template`
	var args []any
	if projectID != "" {
		query += ` WHERE project_id = ?`
		args = append(args, projectID)
	}
	query += ` ORDER BY name ASC, id ASC`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list templates", err)
	}
	defer rows.Close()

	out := make([]model.Template, 0)
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, wrap("list templates", err)
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list templates", err)
	}
	return out, nil
}

// UpdateTemplate replaces the mutable fields of a template.
func (s *Store) UpdateTemplate(ctx context.Context, t model.Template) (*model.Template, error) {
	if t.ID == "" {
		return nil, errors.New("store: update template: id is required")
	}
	updatedAt := t.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE template
		SET name = ?, prompt = ?, repo_path = ?, agent_kind = ?, worktree = ?,
		    updated_at = ?,
		    project_id = CASE WHEN ? = '' THEN project_id ELSE ? END,
		    agent_model = ?, agent_effort = ?, agent_account = ?,
		    permission_mode = ?
		WHERE id = ?`,
		t.Name, t.Prompt, nullString(t.RepoPath), nullString(t.AgentKind),
		boolInt(t.Worktree), toMillis(updatedAt), t.ProjectID, t.ProjectID,
		nullString(t.AgentModel), nullString(t.AgentEffort),
		nullString(t.AgentAccount), nullString(t.PermissionMode), t.ID)
	if err != nil {
		return nil, wrapID("update template", t.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("update template", t.ID, err)
	}
	if n == 0 {
		return nil, wrapID("update template", t.ID, ErrNotFound)
	}
	t.UpdatedAt = updatedAt
	return s.GetTemplate(ctx, t.ID)
}

// DeleteTemplate removes a template.
func (s *Store) DeleteTemplate(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM template WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete template", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("delete template", id, err)
	}
	if n == 0 {
		return wrapID("delete template", id, ErrNotFound)
	}
	return nil
}

func scanTemplate(sc rowScanner) (*model.Template, error) {
	var (
		t         model.Template
		worktree  int
		createdAt int64
		updatedAt int64
	)
	if err := sc.Scan(&t.ID, &t.Name, &t.Prompt, &t.RepoPath, &t.AgentKind,
		&worktree, &createdAt, &updatedAt, &t.ProjectID,
		&t.AgentModel, &t.AgentEffort, &t.AgentAccount, &t.PermissionMode); err != nil {
		return nil, err
	}
	t.Worktree = worktree != 0
	t.CreatedAt = fromMillis(createdAt)
	t.UpdatedAt = fromMillis(updatedAt)
	return &t, nil
}
