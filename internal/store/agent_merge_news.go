package store

import (
	"context"
	"database/sql"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Merges for the threads of Agent mode (migration 0128): which started tasks
// have a request that may still be merged, and which merges a thread has not
// heard of.

// startedTask joins task k with its latest action a that started it and the
// thread t of that.
const startedTask = ` FROM task k
	JOIN agent_action a ON a.rowid = (SELECT c.rowid FROM agent_action c WHERE c.task_id = k.id AND c.task_id <> ''
		AND ` + startsTask + ` AND c.state IN ('running', 'done') ORDER BY c.updated_at DESC, c.rowid DESC LIMIT 1)
	JOIN agent_thread t ON t.id = a.thread_id `

// mergeOnRecord is the address of the merged request on record for task k.
const mergeOnRecord = `CASE WHEN json_valid(k.merge_follow) THEN coalesce(json_extract(k.merge_follow, '$.merge.url'), '') ELSE '' END`

// TasksToWatch are the tasks that agents of Agent mode started and whose
// request may still be merged, by project: those that changed since changed
// with a request on record that is not known to be merged, and those in review
// without one that last ran since ran, for a request opened elsewhere.
func (s *Store) TasksToWatch(ctx context.Context, changed, ran time.Time) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT coalesce(k.project_id, ''), k.id`+startedTask+`
		LEFT JOIN project p ON p.id = k.project_id
		WHERE t.archived = 0 AND coalesce(p.archived, 0) = 0 AND k.status <> 'queued' AND k.question IS NULL AND k.updated_at >= ?
		AND (EXISTS (SELECT 1 FROM run r WHERE r.task_id = k.id AND coalesce(r.pr_url, '') NOT IN ('', `+mergeOnRecord+`))
			OR k.status = 'review' AND EXISTS (SELECT 1 FROM run r WHERE r.task_id = k.id AND r.started_at >= ?)
				AND NOT EXISTS (SELECT 1 FROM run r WHERE r.task_id = k.id AND coalesce(r.pr_url, '') <> ''))
		ORDER BY k.updated_at DESC, k.id`, changed.UnixMilli(), ran.UnixMilli())
	if err != nil {
		return nil, wrap("list tasks to watch for a merge", err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var project, id string
		if err := rows.Scan(&project, &id); err != nil {
			return nil, wrap("list tasks to watch for a merge", err)
		}
		out[project] = append(out[project], id)
	}
	return out, wrapNonNil("list tasks to watch for a merge", rows.Err())
}

// MergedAgentTask is a task that an agent of Agent mode started and whose
// request was merged, for the thread that started it last.
type MergedAgentTask struct {
	TaskID, RunID         string
	Action, Thread, Owner string
	ThreadArchived        bool
	Merge                 model.TaskMerge
	// Old: it was merged before threads heard of that.
	Old bool
}

// UnheardMerges are the merges on record that are no news of a thread yet,
// among ids or of every task without ids.
func (s *Store) UnheardMerges(ctx context.Context, ids ...string) ([]MergedAgentTask, error) {
	query := `SELECT k.id, ` + latestRun + `, a.id, t.id, coalesce(t.owner_user_id, '` + model.ActorOperator + `'), t.archived,
		k.merge_follow, k.created_at, (SELECT max(since) FROM agent_merge_news)` + startedTask + `
		WHERE k.merge_follow IS NOT NULL AND ` + mergeOnRecord + ` <> ''
		AND NOT EXISTS (SELECT 1 FROM agent_follow_up f WHERE f.task_id = k.id
			AND f.event = '` + model.FollowUpMerged + `:' || ` + mergeOnRecord + `)`
	if len(ids) == 0 {
		return s.unheardMerges(ctx, query)
	}
	var out []MergedAgentTask
	for len(ids) > 0 {
		chunk := ids[:min(len(ids), readChunk)]
		ids = ids[len(chunk):]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		found, err := s.unheardMerges(ctx, query+` AND k.id IN (`+placeholders(len(chunk))+`)`, args...)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

func (s *Store) unheardMerges(ctx context.Context, query string, args ...any) ([]MergedAgentTask, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list merges for threads", err)
	}
	defer rows.Close()
	var out []MergedAgentTask
	for rows.Next() {
		var m MergedAgentTask
		var follow string
		var created int64
		var since sql.NullInt64
		if err := rows.Scan(&m.TaskID, &m.RunID, &m.Action, &m.Thread, &m.Owner, &m.ThreadArchived, &follow, &created, &since); err != nil {
			return nil, wrap("list merges for threads", err)
		}
		f := decodeMergeFollow(follow)
		if f == nil || f.Merge == nil {
			continue
		}
		m.Merge = *f.Merge
		// A host that does not say when leaves the zero time.
		m.Old = created < since.Int64 && m.Merge.MergedAt.UnixMilli() < since.Int64
		out = append(out, m)
	}
	return out, wrapNonNil("list merges for threads", rows.Err())
}

// KnowsOfMerge reports whether the agent of a thread knows by itself that the
// request at url was merged: it closed the task because of it, or it merged the
// work itself, which finished the task.
func (s *Store) KnowsOfMerge(ctx context.Context, thread, task, url string) (bool, error) {
	var knows bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_action WHERE thread_id = ?1 AND task_id = ?2
			AND name = 'close_task' AND state = 'done')
			AND EXISTS (SELECT 1 FROM event WHERE task_id = ?2 AND type = 'task.done'
				AND json_extract(payload, '$.by') = 'agent_close' AND json_extract(payload, '$.url') = ?3)
		OR EXISTS (SELECT 1 FROM agent_action WHERE thread_id = ?1 AND task_id = ?2 AND name = 'finish_task' AND state = 'done')
			AND EXISTS (SELECT 1 FROM task WHERE id = ?2 AND status = 'done')
			AND coalesce((SELECT json_extract(payload, '$.by') FROM event WHERE task_id = ?2 AND type = 'task.done'
				ORDER BY id DESC LIMIT 1), '') = 'agent'`, thread, task, url).Scan(&knows)
	return knows, wrapNonNil("read who closed a task", err)
}
