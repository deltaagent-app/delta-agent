package store

import (
	"context"
	"database/sql"
	"time"
)

// What each person read in the notification tray (migration 0146). userID is
// empty for the single operator.

// NotificationReads returns up to when a person has read each entry.
func (s *Store) NotificationReads(ctx context.Context, userID string) (map[string]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT item, read_at FROM notification_read WHERE user_id = ?`, userID)
	if err != nil {
		return nil, wrap("list notification reads", err)
	}
	defer rows.Close()
	out := make(map[string]time.Time)
	for rows.Next() {
		var (
			item string
			at   int64
		)
		if err := rows.Scan(&item, &at); err != nil {
			return nil, wrap("list notification reads", err)
		}
		out[item] = fromMillis(at)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list notification reads", err)
	}
	return out, nil
}

// MarkNotificationsRead records that a person read each entry up to its time.
// A later time already stored stays: two tabs may answer out of order.
func (s *Store) MarkNotificationsRead(ctx context.Context, userID string, read map[string]time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("mark notifications read", err)
	}
	defer func() { _ = tx.Rollback() }()
	for item, at := range read {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO notification_read (user_id, item, read_at) VALUES (?, ?, ?)
			ON CONFLICT(user_id, item) DO UPDATE SET read_at = MAX(read_at, excluded.read_at)`,
			userID, item, toMillis(at)); err != nil {
			return wrapID("mark notification read", item, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return wrap("mark notifications read", err)
	}
	return nil
}

// TaskStatusSince is when a task last changed status, zero when its timeline
// does not say.
func (s *Store) TaskStatusSince(ctx context.Context, taskID string) (time.Time, error) {
	var at sql.NullInt64
	if err := s.db.QueryRowContext(ctx,
		`SELECT MAX(created_at) FROM event WHERE task_id = ? AND type = 'task.status'`, taskID).Scan(&at); err != nil {
		return time.Time{}, wrapID("task status since", taskID, err)
	}
	if !at.Valid {
		return time.Time{}, nil
	}
	return fromMillis(at.Int64), nil
}
