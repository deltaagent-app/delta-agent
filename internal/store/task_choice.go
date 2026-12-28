package store

import (
	"context"
	"encoding/json"

	"deltaagent.app/delta-agent/internal/model"
)

// encodeTaskChoice serialises a choice for the choice column.
func encodeTaskChoice(c *model.TaskChoice) string {
	if c == nil {
		return ""
	}
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeTaskChoice reads the choice t was created with. It is nil when the
// task runs on something else since: the reason and the figures are about
// what was chosen then, and the timeline keeps them. An unreadable value is
// no choice.
func decodeTaskChoice(raw string, t model.Task) *model.TaskChoice {
	if raw == "" {
		return nil
	}
	var c model.TaskChoice
	if err := json.Unmarshal([]byte(raw), &c); err != nil || !c.Describes(t) {
		return nil
	}
	if c.Named == nil {
		c.Named = []string{}
	}
	return &c
}

// OpenWork lists the tasks that use, or are about to use, a subscription:
// live ones, those waiting on background work or subtasks, and queued ones
// that start by themselves. Only what tells which subscription and machine
// they use is filled in.
func (s *Store) OpenWork(ctx context.Context) ([]model.Task, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, status, agent_kind, COALESCE(agent_account, ''), COALESCE(agent_model, ''),
		       runner_id, runner_pool
		FROM task
		WHERE status IN (?, ?, ?, ?) OR (status = ? AND auto_start = 1)
		ORDER BY created_at, id`,
		string(model.TaskStarting), string(model.TaskRunning), string(model.TaskNeedsInput),
		string(model.TaskWaiting), string(model.TaskQueued))
	if err != nil {
		return nil, wrap("list open work", err)
	}
	defer rows.Close()
	var out []model.Task
	for rows.Next() {
		var t model.Task
		var status, pool string
		if err := rows.Scan(&t.ID, &status, &t.AgentKind, &t.AgentAccount, &t.AgentModel, &t.RunnerID, &pool); err != nil {
			return nil, wrap("list open work", err)
		}
		t.Status = model.TaskStatus(status)
		t.RunnerPool, t.RunnerLabels = DecodeRunnerPool(pool)
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list open work", err)
	}
	return out, nil
}
