package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const taskColumns = `id, title, prompt, repo_path, agent_kind, status,
	created_at, updated_at, finished_at, COALESCE(error, ''),
	COALESCE(parent_id, ''), COALESCE(depends_on, ''), auto_start, worktree,
	COALESCE(profile_id, ''), COALESCE(template_id, ''), COALESCE(context, ''),
	COALESCE(schedule_id, ''), COALESCE(project_id, ''), COALESCE(rubric_id, ''), COALESCE(rubric, ''),
	COALESCE(agent_model, ''), COALESCE(agent_effort, ''),
	COALESCE(agent_account, ''), COALESCE(agent_config_dir, ''),
	COALESCE(artifact_refs, ''), COALESCE(subtask_key, ''),
	COALESCE(image_refs, ''), COALESCE(trigger_id, ''), COALESCE(issue_id, ''),
	usage_limited, COALESCE(queue_hold, ''), COALESCE(context_inputs, ''),
	COALESCE(bake_off_id, ''), COALESCE(created_by_task_id, ''),
	start_branch, start_worktree, permission_mode, runner_id,
	COALESCE(created_by_user_id, ''), runner_pool, platform_core, autocompact_tokens,
	COALESCE(choice, ''), COALESCE(question, ''), COALESCE(merge_follow, ''),
	sandbox_settings`

// taskColumnsQualified is taskColumns prefixed with the table name for joins.
const taskColumnsQualified = `task.id, task.title, task.prompt, task.repo_path,
	task.agent_kind, task.status, task.created_at, task.updated_at,
	task.finished_at, COALESCE(task.error, ''), COALESCE(task.parent_id, ''),
	COALESCE(task.depends_on, ''), task.auto_start, task.worktree,
	COALESCE(task.profile_id, ''), COALESCE(task.template_id, ''),
	COALESCE(task.context, ''), COALESCE(task.schedule_id, ''),
	COALESCE(task.project_id, ''),
	COALESCE(task.rubric_id, ''), COALESCE(task.rubric, ''),
	COALESCE(task.agent_model, ''), COALESCE(task.agent_effort, ''),
	COALESCE(task.agent_account, ''), COALESCE(task.agent_config_dir, ''),
	COALESCE(task.artifact_refs, ''), COALESCE(task.subtask_key, ''),
	COALESCE(task.image_refs, ''), COALESCE(task.trigger_id, ''),
	COALESCE(task.issue_id, ''), task.usage_limited,
	COALESCE(task.queue_hold, ''), COALESCE(task.context_inputs, ''),
	COALESCE(task.bake_off_id, ''), COALESCE(task.created_by_task_id, ''),
	task.start_branch, task.start_worktree, task.permission_mode, task.runner_id,
	COALESCE(task.created_by_user_id, ''), task.runner_pool,
	task.platform_core, task.autocompact_tokens, COALESCE(task.choice, ''),
	COALESCE(task.question, ''), COALESCE(task.merge_follow, ''),
	task.sandbox_settings`

// CreateTask inserts a new task together with its full-text index row.
// CreatedAt defaults to now, UpdatedAt to CreatedAt, and Status to queued.
func (s *Store) CreateTask(ctx context.Context, t model.Task) error {
	if t.ID == "" {
		return errors.New("store: create task: id is required")
	}
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	if t.UpdatedAt.IsZero() {
		t.UpdatedAt = t.CreatedAt
	}
	if t.Status == "" {
		t.Status = model.TaskQueued
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("create task", t.ID, err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := insertTask(ctx, tx, t); err != nil {
		return wrapID("create task", t.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("create task", t.ID, err)
	}
	return nil
}

// insertTask writes one prepared task row (defaults already applied), links
// the brief's images to it and indexes it for search, inside tx.
func insertTask(ctx context.Context, tx *sql.Tx, t model.Task) error {
	question, err := encodeTaskQuestion(t.Question)
	if err != nil {
		return err
	}
	sandbox, err := encodeTaskSandbox(t.Sandbox)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO task (id, title, prompt, repo_path, agent_kind, status,
		                  created_at, updated_at, finished_at, error,
		                  parent_id, depends_on, auto_start, worktree,
		                  profile_id, template_id, context, schedule_id, project_id,
		                  rubric_id, rubric, agent_model, agent_effort,
		                  agent_account, agent_config_dir, artifact_refs,
		                  subtask_key, image_refs, trigger_id, issue_id,
		                  usage_limited, queue_hold, context_inputs, bake_off_id,
		                  created_by_task_id, start_branch, start_worktree, permission_mode, runner_id,
		                  created_by_user_id, runner_pool, platform_core, autocompact_tokens,
		                  choice, question, sandbox_settings)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Title, t.Prompt, t.RepoPath, t.AgentKind, string(t.Status),
		toMillis(t.CreatedAt), toMillis(t.UpdatedAt), millisPtr(t.FinishedAt),
		nullString(t.Error), nullString(t.ParentID), nullString(t.DependsOn),
		boolInt(t.AutoStart), boolInt(t.Worktree),
		nullString(t.ProfileID), nullString(t.TemplateID), nullString(t.Context),
		nullString(t.ScheduleID), nullString(t.ProjectID), nullString(t.RubricID),
		nullString(encodeCriteria(t.Rubric)),
		nullString(t.AgentModel), nullString(t.AgentEffort),
		nullString(t.AgentAccount), nullString(t.AgentConfigDir),
		nullString(encodeArtifactRefs(t.ArtifactRefs)),
		nullString(t.SubtaskKey),
		nullString(encodeImageRefs(t.ImageRefs)), nullString(t.TriggerID),
		nullString(t.IssueID), boolInt(t.UsageLimited),
		nullString(encodeQueueHold(t.Status, t.QueueHold)),
		nullString(encodeContextInputs(t.ContextInputs)),
		nullString(t.BakeOffID), nullString(t.CreatedByTaskID),
		t.StartBranch, t.StartWorktree, permissionModeOrCLI(t.PermissionMode), t.RunnerID,
		nullString(t.CreatedByUserID), EncodeRunnerPool(t.RunnerPool, t.RunnerLabels),
		t.PlatformCore, t.AutocompactTokens, nullString(encodeTaskChoice(t.Choice)), question, sandbox); err != nil {
		return err
	}
	// The brief's images now belong to the task: retention deletes them with
	// it and the unsent-upload pruning leaves them alone.
	if err := linkImages(ctx, tx, t.ID, imageRefIDs(t.ImageRefs)); err != nil {
		return err
	}
	return replaceTaskFTS(ctx, tx, t)
}

// sqlExecer is satisfied by *sql.DB and *sql.Tx.
type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// replaceTaskFTS keeps task_fts in sync with one task row. The FTS tables are
// maintained explicitly (see migration 0003), so every write replaces the row.
func replaceTaskFTS(ctx context.Context, ex sqlExecer, t model.Task) error {
	if _, err := ex.ExecContext(ctx, `DELETE FROM task_fts WHERE id = ?`, t.ID); err != nil {
		return err
	}
	_, err := ex.ExecContext(ctx,
		`INSERT INTO task_fts(id, title, prompt) VALUES (?, ?, ?)`, t.ID, t.Title, t.Prompt)
	return err
}

// TaskIDs lists the id of every task, in no particular order: the sweep of
// deleted tasks' wrapper folders reads it once instead of one task at a
// time.
func (s *Store) TaskIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM task`)
	if err != nil {
		return nil, wrap("task ids", err)
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrap("task ids", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("task ids", err)
	}
	return ids, nil
}

// GetTask returns the task with the given id.
func (s *Store) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+taskColumns+` FROM task WHERE id = ?`, id)
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get task", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get task", id, err)
	}
	return t, nil
}

// TaskFilter narrows ListTasks. Zero values mean "no constraint"/no limit.
type TaskFilter struct {
	Statuses []model.TaskStatus
	// ProjectID scopes the list to one project. Empty means every project.
	ProjectID string
	RepoPath  string
	ProfileID string
	AgentKind string
	Query     string // case-insensitive match on title
	Limit     int
	Offset    int
	// Oldest sorts by updated_at oldest first instead of newest first.
	Oldest bool
	// Question lists only the tasks that answer a question about the code
	// (model.Task.IsQuestion). ToReview leaves those out while they are in
	// review, for a list of what a person has to look at.
	Question bool
	ToReview bool
}

// taskWhere builds the shared filter clause for task lists and their counts.
func taskWhere(f TaskFilter) (string, []any) {
	var (
		where []string
		args  []any
	)
	if len(f.Statuses) > 0 {
		placeholders := make([]string, len(f.Statuses))
		for i, st := range f.Statuses {
			placeholders[i] = "?"
			args = append(args, string(st))
		}
		where = append(where, "status IN ("+strings.Join(placeholders, ", ")+")")
	}
	if f.ProjectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, f.ProjectID)
	}
	if f.RepoPath != "" {
		where = append(where, "repo_path = ?")
		args = append(args, f.RepoPath)
	}
	if f.ProfileID != "" {
		where = append(where, "profile_id = ?")
		args = append(args, f.ProfileID)
	}
	if f.AgentKind != "" {
		where = append(where, "agent_kind = ?")
		args = append(args, f.AgentKind)
	}
	if f.Query != "" {
		where = append(where, `title LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLike(f.Query)+"%")
	}
	if f.Question {
		where = append(where, "question IS NOT NULL")
	}
	if f.ToReview {
		where = append(where, toReviewSQL)
	}
	if len(where) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(where, " AND "), args
}

// ListTasks returns tasks matching f, newest update first.
func (s *Store) ListTasks(ctx context.Context, f TaskFilter) ([]model.Task, error) {
	return listTasks(ctx, s.db, f)
}

func listTasks(ctx context.Context, q sqlQueryer, f TaskFilter) ([]model.Task, error) {
	where, args := taskWhere(f)
	query := `SELECT ` + taskColumns + ` FROM task` + where
	limit := f.Limit
	if limit <= 0 {
		limit = -1
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	order := "DESC"
	if f.Oldest {
		order = "ASC"
	}
	query += " ORDER BY updated_at " + order + ", created_at " + order + ", rowid " + order + " LIMIT ? OFFSET ?"
	args = append(args, limit, offset)

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list tasks", err)
	}
	defer rows.Close()

	tasks := make([]model.Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, wrap("list tasks", err)
		}
		tasks = append(tasks, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list tasks", err)
	}
	return tasks, nil
}

// CountTasksByStatusFilter counts the tasks matching f's filters (Limit,
// Offset and Oldest are ignored) by status, in total, and those that answer a
// question. Every known status is present, zero when it has no tasks. Unless f
// asks for questions, one in review is only in the total and in Questions:
// the count of that status is what a person has to review.
func (s *Store) CountTasksByStatusFilter(ctx context.Context, f TaskFilter) (model.TaskCounts, error) {
	out := model.TaskCounts{Counts: map[string]int{
		string(model.TaskQueued):     0,
		string(model.TaskStarting):   0,
		string(model.TaskRunning):    0,
		string(model.TaskNeedsInput): 0,
		string(model.TaskReview):     0,
		string(model.TaskWaiting):    0,
		string(model.TaskDone):       0,
		string(model.TaskFailed):     0,
		string(model.TaskStopped):    0,
	}}
	where, args := taskWhere(f)
	rows, err := s.db.QueryContext(ctx, `SELECT status, question IS NOT NULL AS asks, COUNT(*)
		FROM task`+where+` GROUP BY status, asks`, args...)
	if err != nil {
		return out, wrap("count tasks by status filter", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			status string
			asks   bool
			count  int
		)
		if err := rows.Scan(&status, &asks, &count); err != nil {
			return out, wrap("count tasks by status filter", err)
		}
		out.Total += count
		if asks {
			out.Questions += count
		}
		if !asks || f.Question || status != string(model.TaskReview) {
			out.Counts[status] += count
		}
	}
	if err := rows.Err(); err != nil {
		return out, wrap("count tasks by status filter", err)
	}
	return out, nil
}

// UpdateTask replaces the mutable fields of a task and refreshes its full-text
// index row. created_at is never changed; updated_at defaults to now when zero.
// An empty Status preserves the stored status.
func (s *Store) UpdateTask(ctx context.Context, t model.Task) error {
	if t.ID == "" {
		return errors.New("store: update task: id is required")
	}
	updatedAt := t.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("update task", t.ID, err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE task
		SET title = ?, prompt = ?, repo_path = ?, agent_kind = ?,
		    status = CASE WHEN ? = '' THEN status ELSE ? END,
		    updated_at = ?, finished_at = ?, error = ?,
		    parent_id = ?, depends_on = ?, auto_start = ?, worktree = ?,
		    profile_id = ?, context = ?, schedule_id = ?,
		    project_id = CASE WHEN ? = '' THEN project_id ELSE ? END,
		    rubric_id = ?, rubric = ?, agent_model = ?, agent_effort = ?,
		    agent_account = ?, agent_config_dir = ?, artifact_refs = ?,
		    usage_limited = ?, permission_mode = ?,
		    queue_hold = CASE WHEN (CASE WHEN ? = '' THEN status ELSE ? END) = 'queued'
		                      THEN queue_hold ELSE NULL END
		WHERE id = ?`,
		t.Title, t.Prompt, t.RepoPath, t.AgentKind,
		string(t.Status), string(t.Status),
		toMillis(updatedAt), millisPtr(t.FinishedAt), nullString(t.Error),
		nullString(t.ParentID), nullString(t.DependsOn),
		boolInt(t.AutoStart), boolInt(t.Worktree),
		nullString(t.ProfileID), nullString(t.Context), nullString(t.ScheduleID),
		t.ProjectID, t.ProjectID,
		nullString(t.RubricID), nullString(encodeCriteria(t.Rubric)),
		nullString(t.AgentModel), nullString(t.AgentEffort),
		nullString(t.AgentAccount), nullString(t.AgentConfigDir),
		nullString(encodeArtifactRefs(t.ArtifactRefs)),
		boolInt(t.UsageLimited), permissionModeOrCLI(t.PermissionMode),
		string(t.Status), string(t.Status),
		t.ID)
	if err != nil {
		return wrapID("update task", t.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("update task", t.ID, err)
	}
	if n == 0 {
		return wrapID("update task", t.ID, ErrNotFound)
	}
	if err := replaceTaskFTS(ctx, tx, t); err != nil {
		return wrapID("update task", t.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("update task", t.ID, err)
	}
	return nil
}

// SetTaskStatus updates only the status-related columns of a task, leaving
// created_at and all other fields untouched. Terminal statuses set finished_at;
// non-terminal statuses clear it. Leaving queued clears the queue hold.
func (s *Store) SetTaskStatus(ctx context.Context, id string, st model.TaskStatus, errMsg string) error {
	return setTaskStatus(ctx, s.db, id, st, errMsg)
}

// setTaskStatus is the shared writer used by SetTaskStatus and the atomic
// run-create path, so both apply the same validation and finished_at rules.
func setTaskStatus(ctx context.Context, ex sqlExecer, id string, st model.TaskStatus, errMsg string) error {
	if id == "" {
		return errors.New("store: set task status: id is required")
	}
	if st == "" {
		return errors.New("store: set task status: status is required")
	}
	now := time.Now().UTC()
	var finishedAt any
	if st.Terminal() {
		finishedAt = toMillis(now)
	}

	res, err := ex.ExecContext(ctx, `
		UPDATE task
		SET status = ?, error = ?, updated_at = ?, finished_at = ?,
		    queue_hold = CASE WHEN ? = 'queued' THEN queue_hold ELSE NULL END
		WHERE id = ?`,
		string(st), nullString(errMsg), toMillis(now), finishedAt, string(st), id)
	if err != nil {
		return wrapID("set task status", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("set task status", id, err)
	}
	if n == 0 {
		return wrapID("set task status", id, ErrNotFound)
	}
	return nil
}

// CountTasksByStatus returns a count per task status. Every known status is
// present in the map, with zero for statuses that have no tasks. A question's
// task in review is not counted (toReviewSQL).
func (s *Store) CountTasksByStatus(ctx context.Context) (map[string]int, error) {
	counts := map[string]int{
		string(model.TaskQueued):     0,
		string(model.TaskStarting):   0,
		string(model.TaskRunning):    0,
		string(model.TaskNeedsInput): 0,
		string(model.TaskReview):     0,
		string(model.TaskWaiting):    0,
		string(model.TaskDone):       0,
		string(model.TaskFailed):     0,
		string(model.TaskStopped):    0,
	}

	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM task WHERE `+toReviewSQL+` GROUP BY status`)
	if err != nil {
		return nil, wrap("count tasks by status", err)
	}
	defer rows.Close()

	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, wrap("count tasks by status", err)
		}
		counts[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("count tasks by status", err)
	}
	return counts, nil
}

// CountTasksByStatusFor returns a count per task status, scoped to one project.
// An empty projectID counts every project. A question's task in review is not
// counted (toReviewSQL).
func (s *Store) CountTasksByStatusFor(ctx context.Context, projectID string) (map[string]int, error) {
	counts := map[string]int{
		string(model.TaskQueued):     0,
		string(model.TaskStarting):   0,
		string(model.TaskRunning):    0,
		string(model.TaskNeedsInput): 0,
		string(model.TaskReview):     0,
		string(model.TaskWaiting):    0,
		string(model.TaskDone):       0,
		string(model.TaskFailed):     0,
		string(model.TaskStopped):    0,
	}

	query := `SELECT status, COUNT(*) FROM task WHERE ` + toReviewSQL
	var args []any
	if projectID != "" {
		query += ` AND project_id = ?`
		args = append(args, projectID)
	}
	rows, err := s.db.QueryContext(ctx, query+" GROUP BY status", args...)
	if err != nil {
		return nil, wrap("count tasks by status", err)
	}
	defer rows.Close()

	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, wrap("count tasks by status", err)
		}
		counts[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("count tasks by status", err)
	}
	return counts, nil
}

// CountDoneSinceFor counts done tasks finished at or after since, scoped to one
// project. An empty projectID counts every project.
func (s *Store) CountDoneSinceFor(ctx context.Context, projectID string, since time.Time) (int, error) {
	query := `
		SELECT COUNT(*)
		FROM task
		WHERE status = ? AND finished_at IS NOT NULL AND finished_at >= ?`
	args := []any{string(model.TaskDone), toMillis(since)}
	if projectID != "" {
		query += ` AND project_id = ?`
		args = append(args, projectID)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, wrap("count done since", err)
	}
	return count, nil
}

// CountDoneSince counts tasks with status done whose finished_at is at or after
// since (normally local midnight). Tasks without a finished_at are excluded:
// they were marked done by a legacy path that never recorded the timestamp.
func (s *Store) CountDoneSince(ctx context.Context, since time.Time) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM task
		WHERE status = ? AND finished_at IS NOT NULL AND finished_at >= ?`,
		string(model.TaskDone), toMillis(since)).Scan(&count)
	if err != nil {
		return 0, wrap("count done since", err)
	}
	return count, nil
}

func scanTask(sc rowScanner) (*model.Task, error) {
	var (
		t          model.Task
		status     string
		createdAt  int64
		updatedAt  int64
		finishedAt sql.NullInt64
		autoStart  int
		worktree   int
		rubricJSON string
		refsJSON   string
		imagesJSON string
		usageLimit int
		holdJSON   string
		inputsJSON string
		poolJSON   string
		choiceJSON string
		question   string
		follow     string
		sandbox    string
	)
	if err := sc.Scan(&t.ID, &t.Title, &t.Prompt, &t.RepoPath, &t.AgentKind,
		&status, &createdAt, &updatedAt, &finishedAt, &t.Error,
		&t.ParentID, &t.DependsOn, &autoStart, &worktree,
		&t.ProfileID, &t.TemplateID, &t.Context, &t.ScheduleID, &t.ProjectID,
		&t.RubricID, &rubricJSON, &t.AgentModel, &t.AgentEffort,
		&t.AgentAccount, &t.AgentConfigDir, &refsJSON, &t.SubtaskKey,
		&imagesJSON, &t.TriggerID, &t.IssueID, &usageLimit, &holdJSON,
		&inputsJSON, &t.BakeOffID, &t.CreatedByTaskID,
		&t.StartBranch, &t.StartWorktree, &t.PermissionMode, &t.RunnerID, &t.CreatedByUserID, &poolJSON,
		&t.PlatformCore, &t.AutocompactTokens, &choiceJSON, &question, &follow, &sandbox); err != nil {
		return nil, err
	}
	t.Choice = decodeTaskChoice(choiceJSON, t)
	t.Question = decodeTaskQuestion(question)
	t.MergeFollow = decodeMergeFollow(follow)
	t.Sandbox = decodeTaskSandbox(sandbox)
	t.UsageLimited = usageLimit != 0
	t.RunnerPool, t.RunnerLabels = DecodeRunnerPool(poolJSON)
	t.QueueHold = decodeQueueHold(holdJSON)
	t.ContextInputs = decodeContextInputs(inputsJSON)
	t.Rubric = decodeCriteria(rubricJSON)
	t.ArtifactRefs = decodeArtifactRefs(refsJSON)
	t.ImageRefs = decodeImageRefs(imagesJSON)
	t.Status = model.TaskStatus(status)
	t.CreatedAt = fromMillis(createdAt)
	t.UpdatedAt = fromMillis(updatedAt)
	t.FinishedAt = timePtrFromNull(finishedAt)
	t.AutoStart = autoStart != 0
	t.Worktree = worktree != 0
	return &t, nil
}

// SetTaskUsageLimited records whether a task hit a plan usage limit. It
// reports whether the row changed.
func (s *Store) SetTaskUsageLimited(ctx context.Context, id string, limited bool) (bool, error) {
	if id == "" {
		return false, errors.New("store: set task usage limited: id is required")
	}
	query := `UPDATE task SET usage_limited = ?, updated_at = ? WHERE id = ? AND usage_limited != ?`
	if limited {
		query = `UPDATE task SET usage_limited = 1, updated_at = ? WHERE id = ? AND usage_limited != 1 AND status != 'done'`
		res, err := s.db.ExecContext(ctx, query, toMillis(time.Now().UTC()), id)
		if err != nil {
			return false, wrapID("set task usage limited", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, wrapID("set task usage limited", id, err)
		}
		return n > 0, nil
	}
	res, err := s.db.ExecContext(ctx, query,
		boolInt(false), toMillis(time.Now().UTC()), id, boolInt(false))
	if err != nil {
		return false, wrapID("set task usage limited", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("set task usage limited", id, err)
	}
	return n > 0, nil
}

// SetTaskSchedule records the schedule that created a task. It is a narrow
// UPDATE so the scheduler can set the link later without rewriting the task.
func (s *Store) SetTaskSchedule(ctx context.Context, taskID, scheduleID string) error {
	if taskID == "" {
		return errors.New("store: set task schedule: id is required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE task SET schedule_id = ? WHERE id = ?`, nullString(scheduleID), taskID)
	if err != nil {
		return wrapID("set task schedule", taskID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("set task schedule", taskID, err)
	}
	if n == 0 {
		return wrapID("set task schedule", taskID, ErrNotFound)
	}
	return nil
}

// CountProfileStats aggregates the work history of one profile: task counts by
// bucket, the sum of task cost over every attempt, and the most recent
// activity (run.last_activity_at or task.updated_at). A resumed run counts
// only its increase over the attempt before it, as SpendBetween does.
func (s *Store) CountProfileStats(ctx context.Context, profileID string) (*model.ProfileStats, error) {
	if profileID == "" {
		return nil, errors.New("store: profile stats: profile id is required")
	}
	stats := &model.ProfileStats{}
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN status IN ('starting', 'running', 'waiting') THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status IN ('needs_input', 'review') THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'done' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0)
		FROM task
		WHERE profile_id = ?`, profileID).
		Scan(&stats.Total, &stats.Active, &stats.NeedsInput, &stats.Done, &stats.Failed)
	if err != nil {
		return nil, wrapID("profile stats", profileID, err)
	}
	if err := s.db.QueryRowContext(ctx, `
		SELECT TOTAL(MAX(delta, 0)) FROM (
			SELECT r.cost_usd - CASE WHEN r.resumed = 1 THEN
			    LAG(r.cost_usd, 1, 0) OVER (PARTITION BY r.task_id ORDER BY r.attempt)
			ELSE 0 END AS delta
			FROM run r
			JOIN task t ON t.id = r.task_id
			WHERE t.profile_id = ?
		)`, profileID).Scan(&stats.CostUSD); err != nil {
		return nil, wrapID("profile stats cost", profileID, err)
	}
	var last sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `
		SELECT MAX(at) FROM (
			SELECT MAX(r.last_activity_at) AS at
			FROM run r JOIN task t ON t.id = r.task_id
			WHERE t.profile_id = ?
			UNION ALL
			SELECT MAX(t.updated_at) AS at FROM task t WHERE t.profile_id = ?
		)`, profileID, profileID).Scan(&last); err != nil {
		return nil, wrapID("profile stats activity", profileID, err)
	}
	stats.LastActivityAt = timePtrFromNull(last)
	return stats, nil
}

// ListProfileWork returns the profile's tasks, newest update first.
func (s *Store) ListProfileWork(ctx context.Context, profileID string, limit int) ([]model.Task, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	return listTasks(ctx, s.db, TaskFilter{ProfileID: profileID, Limit: limit})
}

// escapeLike makes a user-supplied string a literal LIKE pattern.
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// encodeArtifactRefs serializes a task's referenced artifacts. An empty list is
// stored as NULL (via nullString) so plain tasks keep a clean row.
func encodeArtifactRefs(refs []model.ArtifactRef) string {
	if len(refs) == 0 {
		return ""
	}
	b, err := json.Marshal(refs)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeArtifactRefs is lenient: a malformed value reads as no references
// rather than failing every task query.
func decodeArtifactRefs(raw string) []model.ArtifactRef {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var refs []model.ArtifactRef
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		return nil
	}
	return refs
}

// permissionModeOrCLI is the stored task mode: a row written without one
// (a test fixture, an import from before modes) ran with the CLI's settings.
func permissionModeOrCLI(m string) string {
	if m == "" {
		return model.PermissionCLI
	}
	return m
}
