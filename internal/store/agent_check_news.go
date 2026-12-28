package store

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Checks for the threads of Agent mode (migration 0130): the executions an
// action asked for, and which of them a thread has not heard of.

// FinishedAgentChecks are the checks that one action ran for a task, all of
// them finished.
type FinishedAgentChecks struct {
	TaskID, RunID         string
	Action, Thread, Owner string
	ThreadArchived        bool
	At                    time.Time
}

// UnheardChecks are the finished checks of actions that are no news of their
// thread yet, of the tasks ids or of every task without ids.
func (s *Store) UnheardChecks(ctx context.Context, ids ...string) ([]FinishedAgentChecks, error) {
	const (
		query = `SELECT k.id, ` + latestRun + `, a.id, t.id, coalesce(t.owner_user_id, '` + model.ActorOperator + `'), t.archived,
			coalesce(max(c.finished_at), max(c.created_at))
			FROM check_run c JOIN task k ON k.id = c.task_id
			JOIN agent_action a ON a.id = c.action_id JOIN agent_thread t ON t.id = a.thread_id
			WHERE c.action_id <> '' AND NOT EXISTS (SELECT 1 FROM agent_follow_up f WHERE f.task_id = k.id
				AND f.event = '` + model.FollowUpChecks + `:' || c.action_id)`
		finished = ` GROUP BY c.action_id HAVING sum(c.status IN ('` + string(model.CheckQueued) + `', '` + string(model.CheckRunning) + `')) = 0`
	)
	if len(ids) == 0 {
		return s.unheardChecks(ctx, query+finished)
	}
	var out []FinishedAgentChecks
	for len(ids) > 0 {
		chunk := ids[:min(len(ids), readChunk)]
		ids = ids[len(chunk):]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		found, err := s.unheardChecks(ctx, query+` AND k.id IN (`+placeholders(len(chunk))+`)`+finished, args...)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

func (s *Store) unheardChecks(ctx context.Context, query string, args ...any) ([]FinishedAgentChecks, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list checks for threads", err)
	}
	defer rows.Close()
	var out []FinishedAgentChecks
	for rows.Next() {
		var c FinishedAgentChecks
		var at int64
		if err := rows.Scan(&c.TaskID, &c.RunID, &c.Action, &c.Thread, &c.Owner, &c.ThreadArchived, &at); err != nil {
			return nil, wrap("list checks for threads", err)
		}
		c.At = fromMillis(at)
		out = append(out, c)
	}
	return out, wrapNonNil("list checks for threads", rows.Err())
}

// ActionCheckRuns are the executions that an action asked for, in run order.
func (s *Store) ActionCheckRuns(ctx context.Context, action string) ([]model.CheckRun, error) {
	if action == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+checkRunColumns+` FROM check_run WHERE action_id = ? AND action_id <> '' ORDER BY rowid`, action)
	if err != nil {
		return nil, wrapID("list the checks of an action", action, err)
	}
	defer rows.Close()
	var out []model.CheckRun
	for rows.Next() {
		r, err := scanCheckRun(rows)
		if err != nil {
			return nil, wrapID("list the checks of an action", action, err)
		}
		out = append(out, *r)
	}
	return out, wrapNonNil("list the checks of an action", rows.Err())
}
