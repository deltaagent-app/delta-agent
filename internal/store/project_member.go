package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Project membership: which projects an account reaches when it
// does not have every project, and with which role in each.

// replaceProjectGrants sets userID's grants to grants inside tx.
func replaceProjectGrants(ctx context.Context, tx *sql.Tx, userID string, grants []model.ProjectGrant, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_member WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, g := range grants {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO project_member (project_id, user_id, role, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?)`, g.ProjectID, userID, g.Role, toMillis(now), toMillis(now)); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("project %s is granted twice: %w", g.ProjectID, ErrDuplicate)
			}
			return err
		}
	}
	return nil
}

// attachProjectGrants fills u.Projects for an account without every
// project.
func (s *Store) attachProjectGrants(ctx context.Context, u *UserRecord) error {
	if u.AllProjects {
		u.Projects = nil
		return nil
	}
	grants, err := s.projectGrants(ctx, u.ID)
	if err != nil {
		return err
	}
	u.Projects = grants[u.ID]
	return nil
}

// projectGrants returns the grants of userID, or of every account when
// userID is empty, by account id and then project name.
func (s *Store) projectGrants(ctx context.Context, userID string) (map[string][]model.ProjectGrant, error) {
	query := `
		SELECT m.user_id, m.project_id, m.role
		FROM project_member m LEFT JOIN project p ON p.id = m.project_id`
	var args []any
	if userID != "" {
		query += ` WHERE m.user_id = ?`
		args = append(args, userID)
	}
	query += ` ORDER BY m.user_id, COALESCE(p.name, ''), m.project_id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]model.ProjectGrant)
	for rows.Next() {
		var user string
		var g model.ProjectGrant
		if err := rows.Scan(&user, &g.ProjectID, &g.Role); err != nil {
			return nil, err
		}
		out[user] = append(out[user], g)
	}
	return out, rows.Err()
}

// projectRowTables are the tables RowProject may read: every row a route
// names by its own id and that belongs to one project.
var projectRowTables = map[string]bool{
	"task": true, "issue": true, "artifact": true, "template": true, "bake_off": true,
	"agent_profile": true, "skill": true, "skill_source": true, "memory": true,
	"schedule": true, "task_trigger": true, "rubric": true, "project_check": true,
	"dialog_rule": true, "learning": true, "agent_setup": true, "image": true,
	"issue_view": true, "secret": true, "sandbox_question": true, "webhook_delivery": true,
}

// RowProject returns the project a row of table belongs to: "" for an
// unfiled row or a shared one (a shared secret). A row that does not exist
// is ErrNotFound. table must be one of projectRowTables.
func (s *Store) RowProject(ctx context.Context, table, id string) (string, error) {
	if !projectRowTables[table] {
		return "", fmt.Errorf("store: row project: table %q has no project rows", table)
	}
	var project sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT project_id FROM `+table+` WHERE id = ?`, id).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return "", wrapID("row project", id, ErrNotFound)
	}
	if err != nil {
		return "", wrapID("row project", id, err)
	}
	return project.String, nil
}
