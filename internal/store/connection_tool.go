package store

import (
	"context"
	"database/sql"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const connectionToolColumns = `project_id, connection_id, tool, setting, reads, fingerprint, decided_by, decided_at,
	title, description, inputs, says_reads, seen_fingerprint, seen_at`

// ConnectionTools are what a project knows and decided about the tools of a
// connection, by name; connectionID "" reads those of all its connections.
func (s *Store) ConnectionTools(ctx context.Context, projectID, connectionID string) ([]model.ConnectionTool, error) {
	return connectionTools(ctx, s.db, projectID, connectionID)
}

func connectionTools(ctx context.Context, q sqlQueryer, projectID, connectionID string) ([]model.ConnectionTool, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+connectionToolColumns+` FROM connection_tool
		WHERE project_id = ? AND (? = '' OR connection_id = ?) ORDER BY connection_id, tool`, projectID, connectionID, connectionID)
	if err != nil {
		return nil, wrap("connection tools", err)
	}
	defer rows.Close()
	out := []model.ConnectionTool{}
	for rows.Next() {
		var (
			t             model.ConnectionTool
			setting       string
			decided, seen sql.NullInt64
		)
		if err := rows.Scan(&t.ProjectID, &t.ConnectionID, &t.Tool, &setting, &t.Reads, &t.Decided, &t.DecidedBy, &decided,
			&t.Title, &t.Description, &t.Inputs, &t.SaysReads, &t.Seen, &seen); err != nil {
			return nil, wrap("connection tools", err)
		}
		t.Setting = model.ToolSetting(setting)
		t.DecidedAt, t.SeenAt = timePtrFromNull(decided), timePtrFromNull(seen)
		out = append(out, t)
	}
	return out, wrapNonNil("connection tools", rows.Err())
}

// SeeConnectionTools stores the tools as the server describes them now. It
// touches no decision. A tool the server no longer has loses its seen form, and
// its row too when nobody decided about it.
func (s *Store) SeeConnectionTools(ctx context.Context, projectID, connectionID string, tools []model.ConnectionTool) error {
	const op = "see connection tools"
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID(op, connectionID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE connection_tool SET seen_fingerprint = ''
		WHERE project_id = ? AND connection_id = ? AND tool != ''`, projectID, connectionID); err != nil {
		return wrapID(op, connectionID, err)
	}
	now := toMillis(time.Now().UTC())
	for _, t := range tools {
		if _, err := tx.ExecContext(ctx, `INSERT INTO connection_tool
			(project_id, connection_id, tool, title, description, inputs, says_reads, seen_fingerprint, seen_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(project_id, connection_id, tool) DO UPDATE SET
				title = excluded.title, description = excluded.description, inputs = excluded.inputs,
				says_reads = excluded.says_reads, seen_fingerprint = excluded.seen_fingerprint, seen_at = excluded.seen_at`,
			projectID, connectionID, t.Tool, t.Title, t.Description, t.Inputs, t.SaysReads, t.Seen, now); err != nil {
			return wrapID(op, connectionID, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM connection_tool
		WHERE project_id = ? AND connection_id = ? AND tool != '' AND seen_fingerprint = '' AND setting = '' AND reads = 0`,
		projectID, connectionID); err != nil {
		return wrapID(op, connectionID, err)
	}
	return wrapErr(op, connectionID, tx.Commit())
}

// DecideConnectionTools stores decisions, all or none: each tool's setting,
// its mark and the form they hold for (Decided).
func (s *Store) DecideConnectionTools(ctx context.Context, projectID, connectionID, by string, tools []model.ConnectionTool) error {
	const op = "decide connection tools"
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID(op, connectionID, err)
	}
	defer func() { _ = tx.Rollback() }()
	now := toMillis(time.Now().UTC())
	for _, t := range tools {
		if _, err := tx.ExecContext(ctx, `INSERT INTO connection_tool
			(project_id, connection_id, tool, setting, reads, fingerprint, decided_by, decided_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(project_id, connection_id, tool) DO UPDATE SET
				setting = excluded.setting, reads = excluded.reads, fingerprint = excluded.fingerprint,
				decided_by = excluded.decided_by, decided_at = excluded.decided_at`,
			projectID, connectionID, t.Tool, string(t.Setting), t.Reads, t.Decided, by, now); err != nil {
			return wrapID(op, connectionID, err)
		}
	}
	return wrapErr(op, connectionID, tx.Commit())
}
