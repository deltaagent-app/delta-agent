package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Timeline types of the pause audit. Each has no task: a pause is
// instance-wide or project-wide. They are listed with the settings changes
// (ListSettingsEvents).
const (
	PausedEvent     = "platform.paused"
	ResumedEvent    = "platform.resumed"
	StoppedAllEvent = "platform.stopped"
)

// ListPauses returns every pause in force, oldest first. The global pause has
// an empty ProjectID.
func (s *Store) ListPauses(ctx context.Context) ([]model.Pause, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT project_id, paused_at, reason, source FROM pause ORDER BY paused_at, rowid`)
	if err != nil {
		return nil, wrap("list pauses", err)
	}
	defer rows.Close()
	out := make([]model.Pause, 0)
	for rows.Next() {
		var (
			p  model.Pause
			at int64
		)
		if err := rows.Scan(&p.ProjectID, &at, &p.Reason, &p.Source); err != nil {
			return nil, wrap("list pauses", err)
		}
		p.PausedAt = fromMillis(at)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list pauses", err)
	}
	return out, nil
}

// SetPause stores p unless its scope is already paused, and appends ev in the
// same transaction when it did. It reports whether the pause is new; an
// existing pause keeps its time, reason and source.
func (s *Store) SetPause(ctx context.Context, p model.Pause, ev model.TimelineEvent) (bool, error) {
	if p.PausedAt.IsZero() {
		p.PausedAt = time.Now().UTC()
	}
	return s.changePause(ctx, ev, func(tx *sql.Tx) (int64, error) {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO pause (project_id, paused_at, reason, source) VALUES (?, ?, ?, ?)
			ON CONFLICT(project_id) DO NOTHING`,
			strings.TrimSpace(p.ProjectID), toMillis(p.PausedAt), p.Reason, p.Source)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	})
}

// ClearPause removes the pause of projectID ("" for the global one) and
// appends ev in the same transaction when there was one. It reports whether a
// pause was removed.
func (s *Store) ClearPause(ctx context.Context, projectID string, ev model.TimelineEvent) (bool, error) {
	return s.changePause(ctx, ev, func(tx *sql.Tx) (int64, error) {
		res, err := tx.ExecContext(ctx, `DELETE FROM pause WHERE project_id = ?`, strings.TrimSpace(projectID))
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	})
}

// changePause runs one row change and, when it touched a row, appends ev, all
// in one transaction: a pause is never recorded without being applied or the
// other way round.
func (s *Store) changePause(ctx context.Context, ev model.TimelineEvent, change func(*sql.Tx) (int64, error)) (bool, error) {
	if ev.Type == "" {
		return false, errors.New("store: change pause: event type is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, wrap("change pause", err)
	}
	defer func() { _ = tx.Rollback() }()
	n, err := change(tx)
	if err != nil {
		return false, wrap("change pause", err)
	}
	if n == 0 {
		return false, nil
	}
	ev.TaskID, ev.RunID, ev.IssueID = "", "", ""
	if err := insertEvent(ctx, tx, ev); err != nil {
		return false, fmt.Errorf("store: change pause: append %q: %w", ev.Type, err)
	}
	if err := tx.Commit(); err != nil {
		return false, wrap("change pause", err)
	}
	return true, nil
}
