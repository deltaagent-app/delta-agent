package store

import (
	"context"
	"database/sql"
	"errors"

	"deltaagent.app/delta-agent/internal/model"
)

// queueOrder is the admission order: the task's issue priority band
// (urgent, high, normal, low; medium, no priority and no issue are all
// normal), then the manual rank inside the band, then FIFO by creation. A
// task that was never reordered ranks by its creation time, so the queue is
// first in, first out until a human reorders it (see ReorderQueue). The band
// must stay in step with model.PriorityQueueRank.
const queueOrder = ` ORDER BY CASE issue.priority WHEN 1 THEN 0 WHEN 2 THEN 1 WHEN 4 THEN 3 ELSE 2 END,
	COALESCE(task.queue_rank, task.created_at) ASC, task.created_at ASC, task.id ASC`

// QueuedTasks returns every queued task in admission order (issue priority
// band, manual rank, then created_at, id). The queue is deliberately
// unbounded in storage; a caller that renders it should apply its own page
// limit.
func (s *Store) QueuedTasks(ctx context.Context) ([]model.Task, error) {
	return s.QueuedTasksFor(ctx, "")
}

// QueuedTasksFor returns the queued tasks of one project in admission order.
// An empty projectID returns every project's queue.
func (s *Store) QueuedTasksFor(ctx context.Context, projectID string) ([]model.Task, error) {
	query := `
		SELECT ` + taskColumnsQualified + `
		FROM task LEFT JOIN issue ON issue.id = task.issue_id
		WHERE task.status = ?`
	args := []any{string(model.TaskQueued)}
	if projectID != "" {
		query += ` AND task.project_id = ?`
		args = append(args, projectID)
	}
	query += queueOrder
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("queued tasks", err)
	}
	defer rows.Close()

	tasks := make([]model.Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, wrap("queued tasks", err)
		}
		tasks = append(tasks, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("queued tasks", err)
	}
	return tasks, nil
}

// QueuePositions maps every queued task id to its 1-based admission position.
func (s *Store) QueuePositions(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT task.id FROM task LEFT JOIN issue ON issue.id = task.issue_id
		WHERE task.status = ?`+queueOrder, string(model.TaskQueued))
	if err != nil {
		return nil, wrap("queue positions", err)
	}
	defer rows.Close()

	positions := make(map[string]int)
	pos := 0
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrap("queue positions", err)
		}
		pos++
		positions[id] = pos
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("queue positions", err)
	}
	return positions, nil
}

// QueuePosition returns the 1-based admission position of one queued task,
// or 0 when the task is not queued.
func (s *Store) QueuePosition(ctx context.Context, taskID string) (int, error) {
	var status string
	err := s.db.QueryRowContext(ctx,
		`SELECT status FROM task WHERE id = ?`, taskID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, wrapID("queue position", taskID, ErrNotFound)
	}
	if err != nil {
		return 0, wrapID("queue position", taskID, err)
	}
	if model.TaskStatus(status) != model.TaskQueued {
		return 0, nil
	}
	positions, err := s.QueuePositions(ctx)
	if err != nil {
		return 0, wrapID("queue position", taskID, err)
	}
	return positions[taskID], nil
}

// DependencyStatus returns the status of a task's dependency. found is false
// when the dependency does not exist, which callers treat as "not done".
func (s *Store) DependencyStatus(ctx context.Context, taskID string) (model.TaskStatus, bool, error) {
	if taskID == "" {
		return "", false, nil
	}
	var status string
	err := s.db.QueryRowContext(ctx,
		`SELECT status FROM task WHERE id = ?`, taskID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, wrapID("dependency status", taskID, err)
	}
	return model.TaskStatus(status), true, nil
}

// ChildTaskIDs lists follow-up tasks created from parentID in creation order.
// Subtasks an agent delegated are listed by ListSubtasks instead.
func (s *Store) ChildTaskIDs(ctx context.Context, parentID string) ([]string, error) {
	if parentID == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM task
		WHERE parent_id = ? AND subtask_key IS NULL
		ORDER BY created_at ASC, rowid ASC`, parentID)
	if err != nil {
		return nil, wrapID("child tasks", parentID, err)
	}
	defer rows.Close()

	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrapID("child tasks", parentID, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("child tasks", parentID, err)
	}
	return ids, nil
}

// CountOpenSubtasks counts the subtasks of parentID whose work is still
// queued or under way (model.OpenSubtaskStatuses).
func (s *Store) CountOpenSubtasks(ctx context.Context, parentID string) (int, error) {
	if parentID == "" {
		return 0, nil
	}
	args := make([]any, 0, len(model.OpenSubtaskStatuses)+1)
	args = append(args, parentID)
	for _, status := range model.OpenSubtaskStatuses {
		args = append(args, string(status))
	}
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM task
		WHERE parent_id = ? AND subtask_key IS NOT NULL
		  AND status IN (`+placeholders(len(model.OpenSubtaskStatuses))+`)`, args...).Scan(&n)
	if err != nil {
		return 0, wrapID("count open subtasks", parentID, err)
	}
	return n, nil
}

// ListSubtasksOf returns the subtasks of each of parentIDs, keyed by parent,
// each list in creation order. Parents without subtasks are absent. The ids
// are read readChunk at a time, so an unlimited task list stays within
// SQLite's bound-variable limit.
func (s *Store) ListSubtasksOf(ctx context.Context, parentIDs []string) (map[string][]model.Task, error) {
	out := make(map[string][]model.Task)
	for start := 0; start < len(parentIDs); start += readChunk {
		if err := s.listSubtasksOf(ctx, parentIDs[start:min(start+readChunk, len(parentIDs))], out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// listSubtasksOf adds the subtasks of one chunk of parents to out. A parent's
// subtasks all come from the chunk that holds it, so each list keeps its
// creation order.
func (s *Store) listSubtasksOf(ctx context.Context, parentIDs []string, out map[string][]model.Task) error {
	args := make([]any, 0, len(parentIDs))
	for _, id := range parentIDs {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskColumns+` FROM task
		WHERE subtask_key IS NOT NULL AND parent_id IN (`+placeholders(len(parentIDs))+`)
		ORDER BY created_at ASC, rowid ASC`, args...)
	if err != nil {
		return wrap("list subtasks of parents", err)
	}
	defer rows.Close()
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return wrap("list subtasks of parents", err)
		}
		out[t.ParentID] = append(out[t.ParentID], *t)
	}
	if err := rows.Err(); err != nil {
		return wrap("list subtasks of parents", err)
	}
	return nil
}

// TaskTitles returns the title of each of ids that exists. A non-empty
// projectID scopes the lookup to that project.
func (s *Store) TaskTitles(ctx context.Context, projectID string, ids []string) (map[string]string, error) {
	out := make(map[string]string)
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ids)+1)
	for _, id := range ids {
		args = append(args, id)
	}
	query := `SELECT id, title FROM task WHERE id IN (` + placeholders(len(ids)) + `)`
	if projectID != "" {
		query += ` AND project_id = ?`
		args = append(args, projectID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("read task titles", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, wrap("read task titles", err)
		}
		out[id] = title
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("read task titles", err)
	}
	return out, nil
}

// ListSubtasks returns the tasks parentID's agent delegated, in creation
// order. A follow-up (no subtask key) is not a subtask.
func (s *Store) ListSubtasks(ctx context.Context, parentID string) ([]model.Task, error) {
	if parentID == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskColumns+` FROM task
		WHERE parent_id = ? AND subtask_key IS NOT NULL
		ORDER BY created_at ASC, rowid ASC`, parentID)
	if err != nil {
		return nil, wrapID("list subtasks", parentID, err)
	}
	defer rows.Close()
	out := make([]model.Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, wrapID("list subtasks", parentID, err)
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list subtasks", parentID, err)
	}
	return out, nil
}
