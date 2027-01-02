package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ErrNotQueued reports that a queue operation named a task that is not (or
// no longer) queued.
var ErrNotQueued = errors.New("task is not queued")

// ErrPermissionChanged refuses an edit made for another permission mode than
// the task has.
var ErrPermissionChanged = errors.New("the permission mode of the task changed meanwhile")

// TaskEdit is a partial update of a queued task. Nil fields are left alone.
type TaskEdit struct {
	Title     *string
	Prompt    *string
	ProfileID *string
	AgentKind *string
	// AgentModel and AgentEffort are written together with the kind they were
	// normalised for.
	AgentModel  *string
	AgentEffort *string
	// AgentAccount and AgentConfigDir are written together: the config
	// directory is the resolved account.
	AgentAccount   *string
	AgentConfigDir *string
	PermissionMode *string
	// PermissionWas is the mode the task has to have still, else nothing is
	// written and the error is ErrPermissionChanged. nil takes any.
	PermissionWas *string
	DependsOn     *string
	AutoStart     *bool
	Worktree      *bool
	// Sandbox replaces what the task changes about its project's sandbox.
	Sandbox *model.TaskSandbox
	// Context replaces the context snapshot. ContextInputs is written with
	// it, and so is PlatformCore when it is set: the two are rendered
	// together.
	Context       *string
	ContextInputs *model.TaskContextInputs
	PlatformCore  *string
	// Rubric replaces the definition-of-done snapshot: the library id, the
	// criteria and their check binding. Ticked criteria are cleared.
	Rubric *TaskRubricSnapshot
	// ClearHold drops the queue hold, because the account it was for is no
	// longer the task's account.
	ClearHold bool
	UpdatedAt time.Time
}

// TaskRubricSnapshot is the rubric a task is judged against.
type TaskRubricSnapshot struct {
	ID       string
	Criteria []string
	CheckIDs []string
}

// EditQueuedTask applies e to a task that is still queued, in one
// transaction with its search row. applied is false, and nothing is written,
// when the task left queued. When the edit cleared a queue hold, prevHold is
// the hold that was dropped.
func (s *Store) EditQueuedTask(ctx context.Context, id string, e TaskEdit) (applied bool, prevHold *model.QueueHold, err error) {
	if id == "" {
		return false, nil, errors.New("store: edit task: id is required")
	}
	updatedAt := e.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, nil, wrapID("edit task", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	var status, holdJSON, mode string
	err = tx.QueryRowContext(ctx,
		`SELECT status, COALESCE(queue_hold, ''), COALESCE(permission_mode, '') FROM task WHERE id = ?`, id).Scan(&status, &holdJSON, &mode)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, wrapID("edit task", id, ErrNotFound)
	}
	if err != nil {
		return false, nil, wrapID("edit task", id, err)
	}
	if model.TaskStatus(status) != model.TaskQueued {
		return false, nil, nil
	}
	if e.PermissionWas != nil && permissionModeOrCLI(mode) != permissionModeOrCLI(*e.PermissionWas) {
		return false, nil, ErrPermissionChanged
	}

	sets := []string{"updated_at = ?"}
	args := []any{toMillis(updatedAt)}
	set := func(column string, value any) {
		sets = append(sets, column+" = ?")
		args = append(args, value)
	}
	if e.Title != nil {
		set("title", *e.Title)
	}
	if e.Prompt != nil {
		set("prompt", *e.Prompt)
	}
	if e.ProfileID != nil {
		set("profile_id", nullString(*e.ProfileID))
	}
	if e.AgentKind != nil {
		set("agent_kind", *e.AgentKind)
	}
	if e.AgentModel != nil {
		set("agent_model", nullString(*e.AgentModel))
	}
	if e.AgentEffort != nil {
		set("agent_effort", nullString(*e.AgentEffort))
	}
	if e.AgentAccount != nil {
		set("agent_account", nullString(*e.AgentAccount))
	}
	if e.AgentConfigDir != nil {
		set("agent_config_dir", nullString(*e.AgentConfigDir))
	}
	if e.PermissionMode != nil {
		set("permission_mode", permissionModeOrCLI(*e.PermissionMode))
	}
	if e.DependsOn != nil {
		set("depends_on", nullString(*e.DependsOn))
	}
	if e.AutoStart != nil {
		set("auto_start", boolInt(*e.AutoStart))
	}
	if e.Worktree != nil {
		set("worktree", boolInt(*e.Worktree))
	}
	if e.Sandbox != nil {
		value, err := encodeTaskSandbox(e.Sandbox)
		if err != nil {
			return false, nil, wrapID("edit task", id, err)
		}
		set("sandbox_settings", value)
	}
	if e.Context != nil {
		set("context", nullString(*e.Context))
		set("context_inputs", nullString(encodeContextInputs(e.ContextInputs)))
		if e.PlatformCore != nil {
			set("platform_core", *e.PlatformCore)
		}
	}
	if e.Rubric != nil {
		set("rubric_id", nullString(e.Rubric.ID))
		set("rubric", nullString(encodeCriteria(e.Rubric.Criteria)))
		var binding []string
		if len(e.Rubric.CheckIDs) == len(e.Rubric.Criteria) {
			binding = e.Rubric.CheckIDs
		}
		set("rubric_check_ids", nullString(encodeCheckIDs(binding)))
	}
	if e.ClearHold {
		sets = append(sets, "queue_hold = NULL", "usage_limited = 0")
		prevHold = decodeQueueHold(holdJSON)
	}
	args = append(args, id, string(model.TaskQueued))
	res, err := tx.ExecContext(ctx,
		`UPDATE task SET `+strings.Join(sets, ", ")+` WHERE id = ? AND status = ?`, args...)
	if err != nil {
		return false, nil, wrapID("edit task", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, nil, wrapID("edit task", id, err)
	} else if n == 0 {
		return false, nil, nil
	}
	if e.Rubric != nil {
		// A queued task has never been reviewed; this only clears rows a
		// direct store write may have left.
		if _, err := tx.ExecContext(ctx, `DELETE FROM rubric_check WHERE task_id = ?`, id); err != nil {
			return false, nil, wrapID("edit task", id, err)
		}
	}
	if e.Title != nil || e.Prompt != nil {
		if err := refreshTaskFTS(ctx, tx, id); err != nil {
			return false, nil, wrapID("edit task", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, nil, wrapID("edit task", id, err)
	}
	return true, prevHold, nil
}

// RenameTask changes a task's title in any status, with its search row.
func (s *Store) RenameTask(ctx context.Context, id, title string) error {
	if id == "" {
		return errors.New("store: rename task: id is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("rename task", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE task SET title = ?, updated_at = ? WHERE id = ?`,
		title, toMillis(time.Now().UTC()), id)
	if err != nil {
		return wrapID("rename task", id, err)
	}
	if err := rowsAffected(res, "rename task", id); err != nil {
		return err
	}
	if err := refreshTaskFTS(ctx, tx, id); err != nil {
		return wrapID("rename task", id, err)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("rename task", id, err)
	}
	return nil
}

// refreshTaskFTS rewrites one task's search row from the stored task.
func refreshTaskFTS(ctx context.Context, tx *sql.Tx, id string) error {
	var t model.Task
	t.ID = id
	if err := tx.QueryRowContext(ctx, `SELECT title, prompt FROM task WHERE id = ?`, id).
		Scan(&t.Title, &t.Prompt); err != nil {
		return err
	}
	return replaceTaskFTS(ctx, tx, t)
}

// ReorderQueue gives the listed queued tasks the order they are listed in.
// They keep the slots they held in the admission order between them, so a
// partial list (one project's tasks, or two neighbours) moves nothing else.
// Every queued task is then renumbered from 1, which ranks all of them ahead
// of tasks created later. The priority band still comes first: a task cannot
// be moved past one in another band. A listed id that is not queued fails
// the whole call with ErrNotQueued.
func (s *Store) ReorderQueue(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return errors.New("store: reorder queue: no task ids")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("reorder queue", err)
	}
	defer func() { _ = tx.Rollback() }()

	order, err := queuedIDs(ctx, tx)
	if err != nil {
		return wrap("reorder queue", err)
	}
	listed := make(map[string]bool, len(ids))
	for _, id := range ids {
		if listed[id] {
			return fmt.Errorf("store: reorder queue: task %s is listed twice", id)
		}
		listed[id] = true
	}
	slots := make([]int, 0, len(ids))
	for i, id := range order {
		if listed[id] {
			slots = append(slots, i)
		}
	}
	if len(slots) != len(ids) {
		queued := make(map[string]bool, len(order))
		for _, id := range order {
			queued[id] = true
		}
		for _, id := range ids {
			if !queued[id] {
				return fmt.Errorf("%w: task %s", ErrNotQueued, id)
			}
		}
	}
	for k, slot := range slots {
		order[slot] = ids[k]
	}
	for i, id := range order {
		if _, err := tx.ExecContext(ctx,
			`UPDATE task SET queue_rank = ? WHERE id = ? AND status = ?`,
			i+1, id, string(model.TaskQueued)); err != nil {
			return wrapID("reorder queue", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return wrap("reorder queue", err)
	}
	return nil
}

// queuedIDs lists every queued task id in admission order.
func queuedIDs(ctx context.Context, q sqlQueryer) ([]string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT task.id FROM task LEFT JOIN issue ON issue.id = task.issue_id
		WHERE task.status = ?`+queueOrder, string(model.TaskQueued))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Reasons DeleteTask refuses.
const (
	// DeleteRefusedStatus: the task is starting, live, waiting or in review.
	DeleteRefusedStatus = "status"
	// DeleteRefusedDependants: a queued task waits for this one.
	DeleteRefusedDependants = "dependants"
	// DeleteRefusedChildren: a subtask or follow-up of it is not finished.
	DeleteRefusedChildren = "children"
	// DeleteRefusedOpen: DeleteProjectAndTasks found tasks of the project
	// that are not done, failed or stopped; TaskIDs names them.
	DeleteRefusedOpen = "open"
)

// DeleteRefusedError explains why DeleteTask left a task in place.
type DeleteRefusedError struct {
	Reason string
	// Task is the task that was refused, "" for DeleteRefusedOpen.
	Task   string
	Status model.TaskStatus
	// TaskIDs are the dependants or children that hold the task.
	TaskIDs []string
}

func (e *DeleteRefusedError) Error() string {
	switch e.Reason {
	case DeleteRefusedDependants:
		return "queued tasks depend on it: " + strings.Join(e.TaskIDs, ", ")
	case DeleteRefusedChildren:
		return "it has unfinished subtasks or follow-ups: " + strings.Join(e.TaskIDs, ", ")
	case DeleteRefusedOpen:
		return "tasks are not finished: " + strings.Join(e.TaskIDs, ", ")
	}
	return "task is " + string(e.Status)
}

// DeleteTask removes one queued or terminal task and everything that belongs
// to it, exactly as retention does (see deleteTaskRows). It refuses, with a
// DeleteRefusedError and nothing written, while the task is in any other
// status, while a queued task depends on it, or while one of its subtasks or
// follow-ups is not finished. It returns the deleted row.
func (s *Store) DeleteTask(ctx context.Context, id string) (*model.Task, error) {
	if id == "" {
		return nil, errors.New("store: delete task: id is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("delete task", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	task, err := deletableTask(ctx, tx, id, nil)
	if err != nil {
		return nil, err
	}
	if _, err := deleteTaskRows(ctx, tx, []string{id}); err != nil {
		return nil, wrapID("delete task", id, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("delete task", id, err)
	}
	return task, nil
}

// deletableTask reads a task that may be deleted now, on its own or in one
// transaction with the tasks in with. Else it is a *DeleteRefusedError.
func deletableTask(ctx context.Context, q deletionQueryer, id string, with []string) (*model.Task, error) {
	task, err := scanTask(q.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM task WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("delete task", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("delete task", id, err)
	}
	if task.Status != model.TaskQueued && !task.Status.Terminal() {
		return nil, &DeleteRefusedError{Reason: DeleteRefusedStatus, Task: id, Status: task.Status}
	}
	for _, held := range []struct{ reason, cond string }{
		{DeleteRefusedDependants, `depends_on = ? AND status = 'queued'`},
		{DeleteRefusedChildren, `parent_id = ? AND status NOT IN ('done', 'failed', 'stopped')`},
	} {
		by, err := taskIDsWhere(ctx, q, held.cond, id)
		if err != nil {
			return nil, wrapID("delete task", id, err)
		}
		by = slices.DeleteFunc(by, func(other string) bool { return slices.Contains(with, other) })
		if len(by) > 0 {
			return nil, &DeleteRefusedError{Reason: held.reason, Task: id, Status: task.Status, TaskIDs: by}
		}
	}
	return task, nil
}

// taskIDsWhere lists the ids of tasks matching a condition, oldest first.
func taskIDsWhere(ctx context.Context, q sqlQueryer, cond string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id FROM task WHERE `+cond+` ORDER BY created_at ASC, id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// deleteChunk bounds the ids bound into one statement.
const deleteChunk = 200

// deleteTaskRows deletes tasks and everything that belongs only to them. It
// is the one cleanup path for DELETE /api/tasks/{id} and retention:
//
//   - runs, their messages and their reply_capture marks cascade from the
//     task row, and message_fts follows the messages through its triggers;
//   - the task's search row (task_fts) and the audit timeline (by task or by
//     run) are deleted explicitly, as are rubric checks, learnings,
//     check runs, project-setup sessions, webhook deliveries, images and
//     watches, none of which has a foreign key.
//
// Artifacts (and their revisions) survive with a dangling task_id, issues
// keep their own activity (issue events carry no task id), and other tasks
// keep a parent_id or depends_on that now names nothing. A bake-off loses the
// contender and is deleted with its last one. It returns the number of task
// rows deleted.
func deleteTaskRows(ctx context.Context, tx *sql.Tx, ids []string) (int, error) {
	bakeOffs, err := bakeOffIDsOf(ctx, tx, ids)
	if err != nil {
		return 0, fmt.Errorf("delete tasks: bake-offs: %w", err)
	}
	total := 0
	for start := 0; start < len(ids); start += deleteChunk {
		end := min(start+deleteChunk, len(ids))
		chunk := ids[start:end]
		in := "(" + placeholders(len(chunk)) + ")"
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		runs := `SELECT id FROM run WHERE task_id IN ` + in
		steps := []struct {
			what  string
			query string
			args  []any
		}{
			{"search row", `DELETE FROM task_fts WHERE id IN ` + in, args},
			// The run_id branch also covers events written without a task id.
			{"events", `DELETE FROM event WHERE task_id IN ` + in + ` OR run_id IN (` + runs + `)`,
				append(append([]any{}, args...), args...)},
			{"rubric checks", `DELETE FROM rubric_check WHERE task_id IN ` + in, args},
			{"learnings", `DELETE FROM learning WHERE task_id IN ` + in, args},
			{"check runs", `DELETE FROM check_run WHERE task_id IN ` + in, args},
			{"agent setups", `DELETE FROM agent_setup WHERE task_id IN ` + in, args},
			// The delivery log rows carry the task's title in their payload.
			{"webhook deliveries", `DELETE FROM webhook_delivery WHERE task_id IN ` + in, args},
			// Images the task's brief and messages carried.
			{"images", `DELETE FROM image WHERE task_id IN ` + in, args},
			// Consent requests are per task; the timeline keeps no copy.
			{"secret requests", `DELETE FROM secret_request WHERE task_id IN ` + in, args},
			{"sandbox questions", `DELETE FROM sandbox_question WHERE task_id IN ` + in, args},
			// Who watched the task.
			{"watches", `DELETE FROM task_watch WHERE task_id IN ` + in, args},
			// Who read it in the notification tray.
			{"notification reads", `DELETE FROM notification_read WHERE item IN (SELECT '` + model.NotificationTaskPrefix + `' || id FROM task WHERE id IN ` + in + `)`, args},
		}
		for _, step := range steps {
			if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
				return 0, fmt.Errorf("delete task %s: %w", step.what, err)
			}
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM task WHERE id IN `+in, args...)
		if err != nil {
			return 0, fmt.Errorf("delete tasks: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("delete tasks: %w", err)
		}
		total += int(n)
	}
	if err := deleteOrphanBakeOffs(ctx, tx, bakeOffs); err != nil {
		return 0, fmt.Errorf("delete tasks: bake-offs: %w", err)
	}
	return total, nil
}

func encodeContextInputs(in *model.TaskContextInputs) string {
	if in == nil {
		return ""
	}
	out := *in
	if out.SkillIDs == nil {
		out.SkillIDs = []string{}
	}
	if out.MemoryIDs == nil {
		out.MemoryIDs = []string{}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(raw)
}

func decodeContextInputs(raw string) *model.TaskContextInputs {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var in model.TaskContextInputs
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return nil
	}
	if in.SkillIDs == nil {
		in.SkillIDs = []string{}
	}
	if in.MemoryIDs == nil {
		in.MemoryIDs = []string{}
	}
	return &in
}
