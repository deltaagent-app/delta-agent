package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ErrDuplicate reports a row that breaks a unique name: a connection name, or
// a secret name within its project.
var ErrDuplicate = errors.New("duplicate name")

// isUniqueViolation recognises SQLite's unique-constraint failure. The driver
// reports it as text only.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// ConnectionRecord is a connection as stored. The credentials stay sealed
// here: the store never sees a plaintext value, and Connection.Env/Headers
// are ignored on write and empty on read.
type ConnectionRecord struct {
	model.Connection
	SealedEnv     string
	SealedHeaders string
}

const connectionColumns = `id, name, description, kind, transport, command, args, url,
	env, headers, enabled, auto_approve_tools, scope, template, created_at, updated_at`

// scanConnection reads one row. Projects is filled by the caller from
// connection_project.
func scanConnection(row rowScanner) (*ConnectionRecord, error) {
	var (
		c                 ConnectionRecord
		kind, args, scope string
		enabled, auto     int
		created, updated  int64
	)
	if err := row.Scan(&c.ID, &c.Name, &c.Description, &kind, &c.Transport, &c.Command,
		&args, &c.URL, &c.SealedEnv, &c.SealedHeaders, &enabled, &auto, &scope, &c.Template,
		&created, &updated); err != nil {
		return nil, err
	}
	c.Kind = model.ConnectionKind(kind)
	c.Scope = normalScope(model.ShareScope(scope))
	if strings.TrimSpace(args) != "" {
		if err := json.Unmarshal([]byte(args), &c.Args); err != nil {
			return nil, fmt.Errorf("decode args of connection %s: %w", c.ID, err)
		}
	}
	c.Enabled = enabled != 0
	c.AutoApproveTools = auto != 0
	c.CreatedAt = fromMillis(created)
	c.UpdatedAt = fromMillis(updated)
	return &c, nil
}

func encodeArgs(args []string) (string, error) {
	if args == nil {
		args = []string{}
	}
	b, err := json.Marshal(args)
	return string(b), err
}

// CreateConnection stores a new connection and the projects it is shared
// with. A taken name is ErrDuplicate.
//
// With by it carries out that accepted action (writeAccepted).
func (s *Store) CreateConnection(ctx context.Context, c ConnectionRecord, by ...AcceptedAction) (*ConnectionRecord, error) {
	if c.ID == "" {
		id, err := newID("con")
		if err != nil {
			return nil, wrap("create connection", err)
		}
		c.ID = id
	}
	now := time.Now().UTC()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = c.CreatedAt
	}
	args, err := encodeArgs(c.Args)
	if err != nil {
		return nil, wrapID("create connection", c.ID, err)
	}
	c.Scope = normalScope(c.Scope)
	err = s.writeAccepted(ctx, by, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO connection (`+connectionColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.Name, c.Description, string(c.Kind), c.Transport, c.Command, args, c.URL,
			c.SealedEnv, c.SealedHeaders, boolInt(c.Enabled), boolInt(c.AutoApproveTools),
			string(c.Scope), c.Template, toMillis(c.CreatedAt), toMillis(c.UpdatedAt)); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("store: create connection %q: %w", c.Name, ErrDuplicate)
			}
			return wrapID("create connection", c.ID, err)
		}
		if err := replaceShare(ctx, tx, connectionShare, c.ID, c.Scope, c.Projects); err != nil {
			return wrapID("create connection", c.ID, err)
		}
		return nil
	})
	if errors.Is(err, ErrDuplicate) || errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, wrapID("create connection", c.ID, err)
	}
	return s.GetConnection(ctx, c.ID)
}

// GetConnection returns one connection.
func (s *Store) GetConnection(ctx context.Context, id string) (*ConnectionRecord, error) {
	c, err := scanConnection(s.db.QueryRowContext(ctx,
		`SELECT `+connectionColumns+` FROM connection WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get connection", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get connection", id, err)
	}
	lists, err := s.shareProjects(ctx, connectionShare, id)
	if err != nil {
		return nil, wrapID("get connection", id, err)
	}
	c.Projects = sharedWith(c.Scope, lists, id)
	return c, nil
}

// ListConnections returns every connection by name.
func (s *Store) ListConnections(ctx context.Context) ([]ConnectionRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+connectionColumns+` FROM connection ORDER BY name ASC`)
	if err != nil {
		return nil, wrap("list connections", err)
	}
	defer rows.Close()
	out := make([]ConnectionRecord, 0)
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, wrap("list connections", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list connections", err)
	}
	rows.Close()
	lists, err := s.shareProjects(ctx, connectionShare, "")
	if err != nil {
		return nil, wrap("list connections", err)
	}
	for i := range out {
		out[i].Projects = sharedWith(out[i].Scope, lists, out[i].ID)
	}
	return out, nil
}

// UpdateConnection replaces every mutable field, the projects it is shared
// with included. created_at and template are immutable.
//
// With by it carries out that accepted action (writeAccepted).
func (s *Store) UpdateConnection(ctx context.Context, c ConnectionRecord, by ...AcceptedAction) (*ConnectionRecord, error) {
	if c.ID == "" {
		return nil, errors.New("store: update connection: id is required")
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = time.Now().UTC()
	}
	args, err := encodeArgs(c.Args)
	if err != nil {
		return nil, wrapID("update connection", c.ID, err)
	}
	c.Scope = normalScope(c.Scope)
	err = s.writeAccepted(ctx, by, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE connection
			SET name = ?, description = ?, kind = ?, transport = ?, command = ?, args = ?,
			    url = ?, env = ?, headers = ?, enabled = ?, auto_approve_tools = ?, scope = ?,
			    updated_at = ?
			WHERE id = ?`,
			c.Name, c.Description, string(c.Kind), c.Transport, c.Command, args, c.URL,
			c.SealedEnv, c.SealedHeaders, boolInt(c.Enabled), boolInt(c.AutoApproveTools),
			string(c.Scope), toMillis(c.UpdatedAt), c.ID)
		if err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("store: update connection %q: %w", c.Name, ErrDuplicate)
			}
			return wrapID("update connection", c.ID, err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return wrapID("update connection", c.ID, err)
		} else if n == 0 {
			return wrapID("update connection", c.ID, ErrNotFound)
		}
		if err := replaceShare(ctx, tx, connectionShare, c.ID, c.Scope, c.Projects); err != nil {
			return wrapID("update connection", c.ID, err)
		}
		return nil
	})
	if errors.Is(err, ErrDuplicate) || errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, wrapID("update connection", c.ID, err)
	}
	return s.GetConnection(ctx, c.ID)
}

// DeleteConnection removes a connection, every project's opt-out of it, the
// projects it was shared with and what they decided about its tools.
func (s *Store) DeleteConnection(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("delete connection", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, table := range []string{"connection_opt_out", "connection_project", "connection_tool"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE connection_id = ?`, id); err != nil {
			return wrapID("delete connection", id, err)
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM connection WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete connection", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrapID("delete connection", id, err)
	} else if n == 0 {
		return wrapID("delete connection", id, ErrNotFound)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("delete connection", id, err)
	}
	return nil
}

// ConnectionOptOuts maps each connection id to the projects that opted out of
// it, in project id order.
func (s *Store) ConnectionOptOuts(ctx context.Context) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT connection_id, project_id FROM connection_opt_out ORDER BY connection_id, project_id`)
	if err != nil {
		return nil, wrap("list connection opt-outs", err)
	}
	defer rows.Close()
	out := make(map[string][]string)
	for rows.Next() {
		var conn, project string
		if err := rows.Scan(&conn, &project); err != nil {
			return nil, wrap("list connection opt-outs", err)
		}
		out[conn] = append(out[conn], project)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list connection opt-outs", err)
	}
	return out, nil
}

// SetConnectionOptOut records (optOut true) or clears a project's opt-out of
// a connection. Both are idempotent.
func (s *Store) SetConnectionOptOut(ctx context.Context, projectID, connectionID string, optOut bool) error {
	var err error
	if optOut {
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO connection_opt_out (project_id, connection_id, created_at)
			VALUES (?, ?, ?)
			ON CONFLICT(project_id, connection_id) DO NOTHING`,
			projectID, connectionID, toMillis(time.Now().UTC()))
	} else {
		_, err = s.db.ExecContext(ctx,
			`DELETE FROM connection_opt_out WHERE project_id = ? AND connection_id = ?`,
			projectID, connectionID)
	}
	if err != nil {
		return wrapID("set connection opt-out", connectionID, err)
	}
	return nil
}
