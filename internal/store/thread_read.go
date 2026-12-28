package store

import (
	"context"
	"database/sql"

	"deltaagent.app/delta-agent/internal/model"
)

// Read state of an Agent thread (migration 0129). It is no activity: neither
// write moves the thread in the list.

// ReadThread records that the owner saw the thread up to the message seq, so a
// reply that arrived after what they saw stays unread. opened, that they just
// opened it, also takes their own unread mark off. changed is false when there
// was nothing to take off.
func (s *Store) ReadThread(ctx context.Context, owner, id string, seq int64, opened bool) (changed bool, err error) {
	return s.changeRead(ctx, owner, id, "read", `UPDATE agent_thread SET
		unread_seq = CASE WHEN unread_seq <= ?1 THEN 0 ELSE unread_seq END,
		marked_unread = CASE WHEN ?2 THEN 0 ELSE marked_unread END
		WHERE id = ?3 AND (unread_seq BETWEEN 1 AND ?1 OR ?2 AND marked_unread = 1)`, seq, opened, id)
}

// UnreadThread marks the thread as unread for its owner.
func (s *Store) UnreadThread(ctx context.Context, owner, id string) (changed bool, err error) {
	return s.changeRead(ctx, owner, id, "unread",
		`UPDATE agent_thread SET marked_unread = 1 WHERE id = ? AND marked_unread = 0`, id)
}

func (s *Store) changeRead(ctx context.Context, owner, id, kind, query string, args ...any) (bool, error) {
	_, changed, err := s.changeThread(ctx, owner, id, kind, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		return n > 0, err
	})
	return changed, err
}
