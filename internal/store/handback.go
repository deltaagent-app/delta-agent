package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// MarkHandedBack records that a human sent these subtasks' outcomes to their
// parent's agent at the given time. It overwrites an earlier send: the column
// holds the latest one, and the timeline keeps every send.
func (s *Store) MarkHandedBack(ctx context.Context, ids []string, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, toMillis(at))
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE task SET handed_back_at = ? WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return wrap("mark subtasks handed back", err)
	}
	return nil
}

// HandedBackAt returns when each of the given tasks' outcomes was last sent
// to its parent. Tasks never handed back are absent from the map.
func (s *Store) HandedBackAt(ctx context.Context, ids []string) (map[string]time.Time, error) {
	out := make(map[string]time.Time)
	for start := 0; start < len(ids); start += readChunk {
		if err := s.handedBackAt(ctx, ids[start:min(start+readChunk, len(ids))], out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) handedBackAt(ctx context.Context, ids []string, out map[string]time.Time) error {
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, handed_back_at FROM task
		 WHERE handed_back_at IS NOT NULL AND id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return wrap("read subtask handbacks", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id string
			at int64
		)
		if err := rows.Scan(&id, &at); err != nil {
			return wrap("read subtask handbacks", err)
		}
		out[id] = fromMillis(at)
	}
	if err := rows.Err(); err != nil {
		return wrap("read subtask handbacks", err)
	}
	return nil
}

// LastAssistantText returns the latest complete assistant text message of a
// run: the agent's final reply once its turn has settled. It is (nil, nil)
// when the agent has not replied in text.
func (s *Store) LastAssistantText(ctx context.Context, runID string) (*model.Message, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+messageColumns+`
		FROM message
		WHERE run_id = ? AND role = ? AND kind = ? AND partial = 0
		  AND TRIM(content) <> ''
		ORDER BY seq DESC
		LIMIT 1`, runID, string(model.RoleAssistant), string(model.KindText))
	m, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapID("last assistant text for run", runID, err)
	}
	return m, nil
}

// readChunk bounds the ids bound into one batched read, well inside SQLite's
// bound-variable limit, whatever the caller's list length.
const readChunk = 500

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
