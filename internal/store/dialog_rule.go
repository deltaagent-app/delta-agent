package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const dialogRuleColumns = `id, project_id, kind, match, pattern, note, enabled,
	uses, last_used_at, created_at, updated_at`

// DialogRuleFilter narrows ListDialogRules.
type DialogRuleFilter struct {
	ProjectID   string
	EnabledOnly bool
}

// CreateDialogRule stores an auto-answer rule.
func (s *Store) CreateDialogRule(ctx context.Context, r model.DialogRule) (*model.DialogRule, error) {
	if r.ID == "" {
		id, err := newID("drl")
		if err != nil {
			return nil, wrap("create dialog rule", err)
		}
		r.ID = id
	}
	if strings.TrimSpace(r.ProjectID) == "" || strings.TrimSpace(r.Pattern) == "" {
		return nil, errors.New("store: create dialog rule: project and pattern are required")
	}
	now := time.Now().UTC()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = r.CreatedAt
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO dialog_rule (id, project_id, kind, match, pattern, note, enabled,
		                         uses, last_used_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.ProjectID, r.Kind, r.Match, r.Pattern, r.Note, boolInt(r.Enabled),
		r.Uses, millisPtr(r.LastUsedAt), toMillis(r.CreatedAt), toMillis(r.UpdatedAt)); err != nil {
		return nil, wrapID("create dialog rule", r.ID, err)
	}
	return s.GetDialogRule(ctx, r.ID)
}

// GetDialogRule returns one rule.
func (s *Store) GetDialogRule(ctx context.Context, id string) (*model.DialogRule, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+dialogRuleColumns+` FROM dialog_rule WHERE id = ?`, id)
	r, err := scanDialogRule(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get dialog rule", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get dialog rule", id, err)
	}
	return r, nil
}

// ListDialogRules returns rules in creation order.
func (s *Store) ListDialogRules(ctx context.Context, f DialogRuleFilter) ([]model.DialogRule, error) {
	var (
		where []string
		args  []any
	)
	if f.ProjectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, f.ProjectID)
	}
	if f.EnabledOnly {
		where = append(where, "enabled = 1")
	}
	query := `SELECT ` + dialogRuleColumns + ` FROM dialog_rule`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at ASC, rowid ASC"
	return queryDialogRules(ctx, s.db, query, args...)
}

func queryDialogRules(ctx context.Context, q sqlQueryer, query string, args ...any) ([]model.DialogRule, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list dialog rules", err)
	}
	defer rows.Close()
	out := make([]model.DialogRule, 0)
	for rows.Next() {
		r, err := scanDialogRule(rows)
		if err != nil {
			return nil, wrap("list dialog rules", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list dialog rules", err)
	}
	return out, nil
}

// UpdateDialogRule replaces a rule's mutable fields. project_id, created_at
// and the use counters are kept.
func (s *Store) UpdateDialogRule(ctx context.Context, r model.DialogRule) (*model.DialogRule, error) {
	if r.ID == "" {
		return nil, errors.New("store: update dialog rule: id is required")
	}
	if strings.TrimSpace(r.Pattern) == "" {
		return nil, errors.New("store: update dialog rule: pattern is required")
	}
	updatedAt := r.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE dialog_rule
		SET kind = ?, match = ?, pattern = ?, note = ?, enabled = ?, updated_at = ?
		WHERE id = ?`,
		r.Kind, r.Match, r.Pattern, r.Note, boolInt(r.Enabled), toMillis(updatedAt), r.ID)
	if err != nil {
		return nil, wrapID("update dialog rule", r.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("update dialog rule", r.ID, err)
	}
	if n == 0 {
		return nil, wrapID("update dialog rule", r.ID, ErrNotFound)
	}
	return s.GetDialogRule(ctx, r.ID)
}

// DeleteDialogRule removes a rule. The answers it gave stay on the timeline.
func (s *Store) DeleteDialogRule(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM dialog_rule WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete dialog rule", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("delete dialog rule", id, err)
	}
	if n == 0 {
		return wrapID("delete dialog rule", id, ErrNotFound)
	}
	return nil
}

// MarkDialogRuleUsed counts one answer the rule gave at at. A rule deleted
// meanwhile is not an error.
func (s *Store) MarkDialogRuleUsed(ctx context.Context, id string, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `
		UPDATE dialog_rule SET uses = uses + 1, last_used_at = ? WHERE id = ?`,
		toMillis(at), id); err != nil {
		return wrapID("mark dialog rule used", id, err)
	}
	return nil
}

func scanDialogRule(sc rowScanner) (*model.DialogRule, error) {
	var (
		r         model.DialogRule
		enabled   int
		lastUsed  sql.NullInt64
		createdAt int64
		updatedAt int64
	)
	if err := sc.Scan(&r.ID, &r.ProjectID, &r.Kind, &r.Match, &r.Pattern, &r.Note,
		&enabled, &r.Uses, &lastUsed, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	r.Enabled = enabled != 0
	r.LastUsedAt = timePtrFromNull(lastUsed)
	r.CreatedAt = fromMillis(createdAt)
	r.UpdatedAt = fromMillis(updatedAt)
	return &r, nil
}
