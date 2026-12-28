package store

import (
	"context"
	"database/sql"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// SaveRequestAdvice keeps what the agent of the owner's thread recommends for a
// request. A thread has one for each request: another takes its place, and
// changed is false for the same one again.
func (s *Store) SaveRequestAdvice(ctx context.Context, owner, thread string, a model.RequestAdvice) (changed bool, err error) {
	if a.ID, err = newID("adv"); err != nil {
		return false, err
	}
	_, changed, err = s.changeThread(ctx, owner, thread, "advice", func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, `INSERT INTO agent_request_advice(id, thread_id, turn, task_id, run_id, request_id, option_index, option_label, reason, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(thread_id, request_id) DO UPDATE SET turn = excluded.turn, option_index = excluded.option_index,
				option_label = excluded.option_label, reason = excluded.reason, created_at = excluded.created_at
			WHERE option_index <> excluded.option_index OR reason <> excluded.reason`,
			a.ID, thread, a.Turn, a.TaskID, a.RunID, a.Request, a.Option, a.Label, a.Reason, time.Now().UnixMilli())
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		return n > 0, err
	})
	return changed, err
}

// RequestAdvice lists what the agent recommended in the owner's thread, oldest
// first. State is not filled in.
func (s *Store) RequestAdvice(ctx context.Context, owner, thread string) ([]model.RequestAdvice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT v.id, v.turn, v.task_id, v.run_id, v.request_id, v.option_index, v.option_label, v.reason, v.created_at
		FROM agent_request_advice v JOIN agent_thread t ON t.id = v.thread_id
		WHERE t.owner_user_id IS ? AND t.id = ? ORDER BY v.created_at, v.rowid`, threadUser(owner), thread)
	if err != nil {
		return nil, wrapID("list request advice", thread, err)
	}
	defer rows.Close()
	var out []model.RequestAdvice
	for rows.Next() {
		var a model.RequestAdvice
		var at int64
		if err := rows.Scan(&a.ID, &a.Turn, &a.TaskID, &a.RunID, &a.Request, &a.Option, &a.Label, &a.Reason, &at); err != nil {
			return nil, wrapID("list request advice", thread, err)
		}
		a.CreatedAt = fromMillis(at)
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list request advice", thread, err)
	}
	return out, nil
}
