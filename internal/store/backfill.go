package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// BackfillDone reports whether a named one-time data backfill completed.
func (s *Store) BackfillDone(ctx context.Context, name string) (bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return false, errors.New("store: backfill done: name is required")
	}
	var done bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM data_backfill WHERE name = ?)`, name).Scan(&done); err != nil {
		return false, fmt.Errorf("store: backfill %q: %w", name, err)
	}
	return done, nil
}

// BackfillCursor returns the rowid a named one-time data backfill last
// finished, or 0 when it has none saved. A pass resumes after it.
func (s *Store) BackfillCursor(ctx context.Context, name string) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, errors.New("store: backfill cursor: name is required")
	}
	var cursor int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT cursor FROM data_backfill_progress WHERE name = ?), 0)`,
		name).Scan(&cursor); err != nil {
		return 0, fmt.Errorf("store: backfill cursor %q: %w", name, err)
	}
	return cursor, nil
}

// SaveBackfillCursor records the rowid a named one-time data backfill last
// finished, so a restart resumes after it.
func (s *Store) SaveBackfillCursor(ctx context.Context, name string, cursor int64) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("store: save backfill cursor: name is required")
	}
	if cursor < 0 {
		return errors.New("store: save backfill cursor: cursor must not be negative")
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO data_backfill_progress (name, cursor, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET cursor = excluded.cursor, updated_at = excluded.updated_at`,
		name, cursor, toMillis(time.Now().UTC())); err != nil {
		return fmt.Errorf("store: save backfill cursor %q: %w", name, err)
	}
	return nil
}

// BackfillNeedsMerge reports whether a named one-time data backfill left
// replaced search terms for MergeMessageSearch to purge.
func (s *Store) BackfillNeedsMerge(ctx context.Context, name string) (bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return false, errors.New("store: backfill needs merge: name is required")
	}
	var needs bool
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT needs_merge FROM data_backfill_progress WHERE name = ?), 0)`,
		name).Scan(&needs); err != nil {
		return false, fmt.Errorf("store: backfill needs merge %q: %w", name, err)
	}
	return needs, nil
}

// MarkBackfillNeedsMerge records that a named one-time data backfill rewrote
// search rows with FTS5's ordinary delete, so its next step (or restart) must
// purge the replaced terms with MergeMessageSearch. It keeps any saved cursor.
func (s *Store) MarkBackfillNeedsMerge(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("store: mark backfill needs merge: name is required")
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO data_backfill_progress (name, cursor, needs_merge, updated_at) VALUES (?, 0, 1, ?)
		ON CONFLICT(name) DO UPDATE SET needs_merge = 1, updated_at = excluded.updated_at`,
		name, toMillis(time.Now().UTC())); err != nil {
		return fmt.Errorf("store: mark backfill %q needs merge: %w", name, err)
	}
	return nil
}

// MarkBackfillDone records that a named one-time data backfill completed and
// drops its saved cursor.
func (s *Store) MarkBackfillDone(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("store: mark backfill done: name is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: mark backfill %q done: %w", name, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO data_backfill (name, completed_at) VALUES (?, ?)
		ON CONFLICT(name) DO UPDATE SET completed_at = excluded.completed_at`,
		name, toMillis(time.Now().UTC())); err != nil {
		return fmt.Errorf("store: mark backfill %q done: %w", name, err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM data_backfill_progress WHERE name = ?`, name); err != nil {
		return fmt.Errorf("store: mark backfill %q done: %w", name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: mark backfill %q done: %w", name, err)
	}
	return nil
}
