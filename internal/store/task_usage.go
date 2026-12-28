package store

import (
	"context"

	"deltaagent.app/delta-agent/internal/model"
)

// TaskUsages returns each task's usage over all its runs, keyed by task id.
// Tasks with no reported usage are absent. A resumed run contributes only the
// increase over the attempt before it (never less than zero); a fresh run
// contributes its full reported usage. Parts are grouped by subscription
// (agent kind and, for Claude, account; legacy Claude runs with an empty
// account count as "default") and reported model, ordered by first attempt.
func (s *Store) TaskUsages(ctx context.Context, taskIDs []string) (map[string]*model.TaskUsage, error) {
	ids := make([]string, 0, len(taskIDs))
	seen := make(map[string]bool, len(taskIDs))
	for _, id := range taskIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	out := make(map[string]*model.TaskUsage)
	for start := 0; start < len(ids); start += readChunk {
		if err := s.taskUsages(ctx, ids[start:min(start+readChunk, len(ids))], out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// taskUsages reads one chunk of tasks into out.
func (s *Store) taskUsages(ctx context.Context, taskIDs []string, out map[string]*model.TaskUsage) error {
	args := make([]any, len(taskIDs))
	for i, id := range taskIDs {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, `
		WITH runs AS (
			SELECT r.task_id,
			       r.attempt,
			       r.agent_kind,
			       CASE WHEN r.agent_kind = 'claude' AND COALESCE(r.agent_account, '') = ''
			            THEN 'default' ELSE COALESCE(r.agent_account, '') END AS agent_account,
			       COALESCE(r.model, '') AS model,
			       CASE WHEN r.resumed = 1 THEN
			           MAX(r.tokens_input - LAG(r.tokens_input, 1, 0) OVER (PARTITION BY r.task_id ORDER BY r.attempt), 0)
			       ELSE r.tokens_input END AS input_delta,
			       CASE WHEN r.resumed = 1 THEN
			           MAX(r.tokens_output - LAG(r.tokens_output, 1, 0) OVER (PARTITION BY r.task_id ORDER BY r.attempt), 0)
			       ELSE r.tokens_output END AS output_delta,
			       CASE WHEN r.resumed = 1 THEN
			           MAX(r.tokens_reasoning - LAG(r.tokens_reasoning, 1, 0) OVER (PARTITION BY r.task_id ORDER BY r.attempt), 0)
			       ELSE r.tokens_reasoning END AS reasoning_delta,
			       CASE WHEN r.resumed = 1 THEN
			           MAX(r.tokens_cache_read - LAG(r.tokens_cache_read, 1, 0) OVER (PARTITION BY r.task_id ORDER BY r.attempt), 0)
			       ELSE r.tokens_cache_read END AS cache_read_delta,
			       CASE WHEN r.resumed = 1 THEN
			           MAX(r.tokens_cache_write - LAG(r.tokens_cache_write, 1, 0) OVER (PARTITION BY r.task_id ORDER BY r.attempt), 0)
			       ELSE r.tokens_cache_write END AS cache_write_delta,
			       CASE WHEN r.resumed = 1 THEN
			           MAX(r.cost_usd - LAG(r.cost_usd, 1, 0) OVER (PARTITION BY r.task_id ORDER BY r.attempt), 0)
			       ELSE r.cost_usd END AS cost_delta,
			       CASE WHEN r.tokens_input <> 0 OR r.tokens_output <> 0 OR r.tokens_reasoning <> 0
			                 OR r.tokens_cache_read <> 0 OR r.tokens_cache_write <> 0
			                 OR r.cost_usd <> 0 OR COALESCE(r.model, '') <> '' OR r.context_window <> 0
			            THEN 1 ELSE 0 END AS reported
			FROM run r
			WHERE r.task_id IN (`+placeholders(len(taskIDs))+`)
		)
		SELECT task_id, agent_kind, agent_account, model,
		       COALESCE(SUM(input_delta), 0), COALESCE(SUM(output_delta), 0),
		       COALESCE(SUM(reasoning_delta), 0), COALESCE(SUM(cache_read_delta), 0),
		       COALESCE(SUM(cache_write_delta), 0), COALESCE(SUM(cost_delta), 0)
		FROM runs
		WHERE reported = 1
		GROUP BY task_id, agent_kind, agent_account, model
		ORDER BY task_id, MIN(attempt), agent_kind, agent_account, model`, args...)
	if err != nil {
		return wrap("task usages", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			taskID, kind, account, modelName string
			input, output, reasoning         int64
			cacheRead, cacheWrite            int64
			cost                             float64
		)
		if err := rows.Scan(&taskID, &kind, &account, &modelName,
			&input, &output, &reasoning, &cacheRead, &cacheWrite, &cost); err != nil {
			return wrap("task usages", err)
		}
		u := out[taskID]
		if u == nil {
			u = &model.TaskUsage{}
			out[taskID] = u
		}
		part := model.TaskUsagePart{
			AgentKind: kind, AgentAccount: account, Model: modelName,
			Input: input, Output: output, Reasoning: reasoning,
			CacheRead: cacheRead, CacheWrite: cacheWrite, CostUSD: cost,
		}
		u.Breakdown = append(u.Breakdown, part)
		u.Input += part.Input
		u.Output += part.Output
		u.Reasoning += part.Reasoning
		u.CacheRead += part.CacheRead
		u.CacheWrite += part.CacheWrite
		u.CostUSD += part.CostUSD
	}
	if err := rows.Err(); err != nil {
		return wrap("task usages", err)
	}
	return nil
}
