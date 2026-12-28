package store

import (
	"context"
	"database/sql"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// shareTable names the allow-list of a connection or shared secret: the
// projects a scope of projects reaches.
type shareTable struct{ table, idColumn string }

var (
	connectionShare = shareTable{table: "connection_project", idColumn: "connection_id"}
	secretShare     = shareTable{table: "secret_project", idColumn: "secret_id"}
)

// normalScope maps an unset scope to all, the default.
func normalScope(s model.ShareScope) model.ShareScope {
	if s == model.ShareProjects {
		return s
	}
	return model.ShareAll
}

// replaceShare writes one item's allow-list inside tx: the projects of a
// scope of projects, or none for a scope of all.
func replaceShare(ctx context.Context, tx *sql.Tx, t shareTable, id string, scope model.ShareScope, projects []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+t.table+` WHERE `+t.idColumn+` = ?`, id); err != nil {
		return err
	}
	if scope != model.ShareProjects {
		return nil
	}
	now := toMillis(time.Now().UTC())
	for _, p := range projects {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO `+t.table+` (`+t.idColumn+`, project_id, created_at) VALUES (?, ?, ?)
			ON CONFLICT DO NOTHING`, id, p, now); err != nil {
			return err
		}
	}
	return nil
}

// shareProjects maps each item id to the projects on its allow-list, in
// project id order. With id set it reads that item's list only.
func (s *Store) shareProjects(ctx context.Context, t shareTable, id string) (map[string][]string, error) {
	query := `SELECT ` + t.idColumn + `, project_id FROM ` + t.table
	var args []any
	if id != "" {
		query += ` WHERE ` + t.idColumn + ` = ?`
		args = append(args, id)
	}
	query += ` ORDER BY ` + t.idColumn + `, project_id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]string)
	for rows.Next() {
		var item, project string
		if err := rows.Scan(&item, &project); err != nil {
			return nil, err
		}
		out[item] = append(out[item], project)
	}
	return out, rows.Err()
}

// sharedWith is the allow-list to report for an item: its projects under a
// scope of projects, and an empty list under a scope of all.
func sharedWith(scope model.ShareScope, lists map[string][]string, id string) []string {
	if scope != model.ShareProjects {
		return []string{}
	}
	return append([]string{}, lists[id]...)
}
