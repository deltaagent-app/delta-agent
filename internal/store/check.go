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

// keepCheckRuns is how many executions of one check are kept per task. Older
// rows are pruned whenever a new one is queued; the timeline keeps the
// pass/fail record of every run.
const keepCheckRuns = 5

const checkColumns = `id, COALESCE(project_id, ''), name, command, timeout_seconds,
	enabled, run_on_review, created_at, updated_at`

const checkRunColumns = `id, task_id, COALESCE(run_id, ''), check_id, name, command,
	dir, source, status, exit_code, output, output_truncated, reason,
	commit_id, tree, duration_ms, created_at, started_at, finished_at, action_id`

// CheckFilter narrows ListChecks.
type CheckFilter struct {
	ProjectID   string
	EnabledOnly bool
}

// CreateCheck stores a check definition.
func (s *Store) CreateCheck(ctx context.Context, c model.Check) (*model.Check, error) {
	if c.ID == "" {
		id, err := newID("chk")
		if err != nil {
			return nil, wrap("create check", err)
		}
		c.ID = id
	}
	if strings.TrimSpace(c.Name) == "" || strings.TrimSpace(c.Command) == "" {
		return nil, errors.New("store: create check: name and command are required")
	}
	now := time.Now().UTC()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = c.CreatedAt
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO project_check (id, project_id, name, command, timeout_seconds,
		                           enabled, run_on_review, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, nullString(c.ProjectID), c.Name, c.Command, c.TimeoutSeconds,
		boolInt(c.Enabled), boolInt(c.RunOnReview),
		toMillis(c.CreatedAt), toMillis(c.UpdatedAt)); err != nil {
		return nil, wrapID("create check", c.ID, err)
	}
	return s.GetCheck(ctx, c.ID)
}

// GetCheck returns one check definition.
func (s *Store) GetCheck(ctx context.Context, id string) (*model.Check, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+checkColumns+` FROM project_check WHERE id = ?`, id)
	c, err := scanCheck(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get check", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get check", id, err)
	}
	return c, nil
}

// ListChecks returns check definitions in run order: creation order, with
// checks created in the same millisecond kept in insertion order.
func (s *Store) ListChecks(ctx context.Context, f CheckFilter) ([]model.Check, error) {
	var (
		where []string
		args  []any
	)
	if f.ProjectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, f.ProjectID)
	}
	if f.EnabledOnly {
		where = append(where, "enabled = 1")
	}
	query := `SELECT ` + checkColumns + ` FROM project_check`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at ASC, rowid ASC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list checks", err)
	}
	defer rows.Close()
	out := make([]model.Check, 0)
	for rows.Next() {
		c, err := scanCheck(rows)
		if err != nil {
			return nil, wrap("list checks", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list checks", err)
	}
	return out, nil
}

// UpdateCheck replaces the mutable fields of a check. project_id and
// created_at are immutable.
func (s *Store) UpdateCheck(ctx context.Context, c model.Check) (*model.Check, error) {
	if c.ID == "" {
		return nil, errors.New("store: update check: id is required")
	}
	if strings.TrimSpace(c.Name) == "" || strings.TrimSpace(c.Command) == "" {
		return nil, errors.New("store: update check: name and command are required")
	}
	updatedAt := c.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE project_check
		SET name = ?, command = ?, timeout_seconds = ?, enabled = ?,
		    run_on_review = ?, updated_at = ?
		WHERE id = ?`,
		c.Name, c.Command, c.TimeoutSeconds, boolInt(c.Enabled),
		boolInt(c.RunOnReview), toMillis(updatedAt), c.ID)
	if err != nil {
		return nil, wrapID("update check", c.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("update check", c.ID, err)
	}
	if n == 0 {
		return nil, wrapID("update check", c.ID, ErrNotFound)
	}
	return s.GetCheck(ctx, c.ID)
}

// DeleteCheck removes a definition. Its runs stay readable through their
// snapshotted name and command.
func (s *Store) DeleteCheck(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("delete check", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `DELETE FROM project_check WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete check", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("delete check", id, err)
	}
	if n == 0 {
		return wrapID("delete check", id, ErrNotFound)
	}
	// Unbind it from library rubrics, so a later rubric edit does not trip
	// over a missing check. Task snapshots keep their binding as history.
	rows, err := tx.QueryContext(ctx,
		`SELECT id, check_ids FROM rubric WHERE check_ids LIKE '%' || ? || '%'`, id)
	if err != nil {
		return wrapID("delete check", id, err)
	}
	bound := map[string][]string{}
	for rows.Next() {
		var rubricID, raw string
		if err := rows.Scan(&rubricID, &raw); err != nil {
			_ = rows.Close()
			return wrapID("delete check", id, err)
		}
		bound[rubricID] = decodeCheckIDs(raw)
	}
	if err := rows.Close(); err != nil {
		return wrapID("delete check", id, err)
	}
	for rubricID, ids := range bound {
		for i := range ids {
			if ids[i] == id {
				ids[i] = ""
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rubric SET check_ids = ? WHERE id = ?`,
			nullString(encodeCheckIDs(ids)), rubricID); err != nil {
			return wrapID("delete check", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return wrapID("delete check", id, err)
	}
	return nil
}

// CountEnabledChecks counts a project's enabled checks.
func (s *Store) CountEnabledChecks(ctx context.Context, projectID string) (int, error) {
	if projectID == "" {
		return 0, nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM project_check WHERE project_id = ? AND enabled = 1`,
		projectID).Scan(&n); err != nil {
		return 0, wrapID("count checks", projectID, err)
	}
	return n, nil
}

// QueueCheckRuns inserts queued executions in one transaction and prunes each
// (task, check) pair down to the keepCheckRuns rows queued last. Ids and
// created_at are filled in; the stored rows are returned in order.
//
// Which execution is newer is decided by rowid, the insertion order, never by
// created_at: that is the wall clock, which can step backwards between two
// queues (WSL2 time sync steps it back about 0.1 s every 30 s). Ordering by
// it would prune the row just inserted and report an older result as latest.
func (s *Store) QueueCheckRuns(ctx context.Context, runs []model.CheckRun) ([]model.CheckRun, error) {
	if len(runs) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrap("queue check runs", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	out := make([]model.CheckRun, 0, len(runs))
	for _, r := range runs {
		if r.TaskID == "" || r.CheckID == "" {
			return nil, errors.New("store: queue check run: task and check ids are required")
		}
		if r.ID == "" {
			id, err := newID("ckr")
			if err != nil {
				return nil, wrap("queue check runs", err)
			}
			r.ID = id
		}
		if r.CreatedAt.IsZero() {
			r.CreatedAt = now
		}
		if r.Status == "" {
			r.Status = model.CheckQueued
		}
		if r.Source == "" {
			r.Source = model.CheckSourceReview
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO check_run (id, task_id, run_id, check_id, name, command, dir,
			                       source, status, created_at, action_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.TaskID, nullString(r.RunID), r.CheckID, r.Name, r.Command, r.Dir,
			r.Source, string(r.Status), toMillis(r.CreatedAt), r.ActionID); err != nil {
			return nil, wrapID("queue check run", r.ID, err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM check_run
			WHERE task_id = ? AND check_id = ? AND id NOT IN (
				SELECT id FROM check_run WHERE task_id = ? AND check_id = ?
				ORDER BY rowid DESC LIMIT ?)`,
			r.TaskID, r.CheckID, r.TaskID, r.CheckID, keepCheckRuns); err != nil {
			return nil, wrapID("prune check runs", r.TaskID, err)
		}
		out = append(out, r)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrap("queue check runs", err)
	}
	return out, nil
}

// StartCheckRun moves a queued execution to running. It reports false when
// the row is no longer queued (it was cancelled or interrupted meanwhile).
func (s *Store) StartCheckRun(ctx context.Context, id string, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE check_run SET status = ?, started_at = ?
		WHERE id = ? AND status = ?`,
		string(model.CheckRunning), toMillis(at), id, string(model.CheckQueued))
	if err != nil {
		return false, wrapID("start check run", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("start check run", id, err)
	}
	return n == 1, nil
}

// FinishCheckRun records the result of an execution that is still queued or
// running. It reports false when the row had already finished, so a late
// writer cannot overwrite a result.
func (s *Store) FinishCheckRun(ctx context.Context, r model.CheckRun) (bool, error) {
	if r.ID == "" {
		return false, errors.New("store: finish check run: id is required")
	}
	finished := time.Now().UTC()
	if r.FinishedAt != nil {
		finished = *r.FinishedAt
	}
	var exit any
	if r.ExitCode != nil {
		exit = *r.ExitCode
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE check_run
		SET status = ?, exit_code = ?, output = ?, output_truncated = ?,
		    reason = ?, commit_id = ?, tree = ?, duration_ms = ?,
		    started_at = COALESCE(started_at, ?), finished_at = ?
		WHERE id = ? AND status IN (?, ?)`,
		string(r.Status), exit, r.Output, boolInt(r.OutputTruncated),
		r.Reason, r.Commit, r.Tree, r.DurationMS, millisPtr(r.StartedAt), toMillis(finished),
		r.ID, string(model.CheckQueued), string(model.CheckRunning))
	if err != nil {
		return false, wrapID("finish check run", r.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("finish check run", r.ID, err)
	}
	return n == 1, nil
}

// InterruptCheckRuns marks every execution left queued or running by a
// previous process as error with reason "interrupted". It returns the task
// ids touched.
func (s *Store) InterruptCheckRuns(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT task_id FROM check_run WHERE status IN (?, ?)`,
		string(model.CheckQueued), string(model.CheckRunning))
	if err != nil {
		return nil, wrap("interrupt check runs", err)
	}
	tasks := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, wrap("interrupt check runs", err)
		}
		tasks = append(tasks, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, wrap("interrupt check runs", err)
	}
	if err := rows.Close(); err != nil {
		return nil, wrap("interrupt check runs", err)
	}
	if len(tasks) == 0 {
		return tasks, nil
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE check_run SET status = ?, reason = 'interrupted', finished_at = ?
		WHERE status IN (?, ?)`,
		string(model.CheckError), time.Now().UnixMilli(),
		string(model.CheckQueued), string(model.CheckRunning)); err != nil {
		return nil, wrap("interrupt check runs", err)
	}
	return tasks, nil
}

// GetCheckRun returns one execution.
func (s *Store) GetCheckRun(ctx context.Context, id string) (*model.CheckRun, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+checkRunColumns+` FROM check_run WHERE id = ?`, id)
	r, err := scanCheckRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get check run", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get check run", id, err)
	}
	return r, nil
}

// LatestCheckRuns returns, for every check that ran for a task, the execution
// queued last, in queue order. Like the pruning in QueueCheckRuns it orders by
// rowid, not by the wall-clock created_at.
func (s *Store) LatestCheckRuns(ctx context.Context, taskID string) ([]model.CheckRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+checkRunColumns+` FROM (
			SELECT *, ROW_NUMBER() OVER (
				PARTITION BY check_id ORDER BY rowid DESC) AS rn,
				rowid AS rid
			FROM check_run WHERE task_id = ?)
		WHERE rn = 1
		ORDER BY rid ASC`, taskID)
	if err != nil {
		return nil, wrapID("latest check runs", taskID, err)
	}
	defer rows.Close()
	out := make([]model.CheckRun, 0)
	for rows.Next() {
		r, err := scanCheckRun(rows)
		if err != nil {
			return nil, wrapID("latest check runs", taskID, err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("latest check runs", taskID, err)
	}
	return out, nil
}

// SetTaskRubricCheckIDs stores the check binding snapshot taken with the
// task's rubric. An all-empty binding is stored as NULL.
func (s *Store) SetTaskRubricCheckIDs(ctx context.Context, taskID string, ids []string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE task SET rubric_check_ids = ? WHERE id = ?`,
		nullString(encodeCheckIDs(ids)), taskID); err != nil {
		return wrapID("set task rubric checks", taskID, err)
	}
	return nil
}

// TaskRubricCheckIDs reads a task's check binding snapshot; nil when none.
func (s *Store) TaskRubricCheckIDs(ctx context.Context, taskID string) ([]string, error) {
	var raw sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT rubric_check_ids FROM task WHERE id = ?`, taskID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("task rubric checks", taskID, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("task rubric checks", taskID, err)
	}
	return decodeCheckIDs(raw.String), nil
}

// encodeCheckIDs serializes a criterion-aligned binding. It returns "" when
// no position is bound, so unbound rubrics stay NULL.
func encodeCheckIDs(ids []string) string {
	clean := make([]string, len(ids))
	bound := false
	for i, id := range ids {
		clean[i] = strings.TrimSpace(id)
		if clean[i] != "" {
			bound = true
		}
	}
	if !bound {
		return ""
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeCheckIDs reads a stored binding. A malformed value reads as unbound.
func decodeCheckIDs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil
	}
	bound := false
	for i := range ids {
		ids[i] = strings.TrimSpace(ids[i])
		if ids[i] != "" {
			bound = true
		}
	}
	if !bound {
		return nil
	}
	return ids
}

func scanCheck(sc rowScanner) (*model.Check, error) {
	var (
		c           model.Check
		enabled     int
		runOnReview int
		createdAt   int64
		updatedAt   int64
	)
	if err := sc.Scan(&c.ID, &c.ProjectID, &c.Name, &c.Command, &c.TimeoutSeconds,
		&enabled, &runOnReview, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	c.Enabled = enabled != 0
	c.RunOnReview = runOnReview != 0
	c.CreatedAt = fromMillis(createdAt)
	c.UpdatedAt = fromMillis(updatedAt)
	return &c, nil
}

func scanCheckRun(sc rowScanner) (*model.CheckRun, error) {
	var (
		r          model.CheckRun
		status     string
		exitCode   sql.NullInt64
		truncated  int
		createdAt  int64
		startedAt  sql.NullInt64
		finishedAt sql.NullInt64
	)
	if err := sc.Scan(&r.ID, &r.TaskID, &r.RunID, &r.CheckID, &r.Name, &r.Command,
		&r.Dir, &r.Source, &status, &exitCode, &r.Output, &truncated, &r.Reason,
		&r.Commit, &r.Tree, &r.DurationMS, &createdAt, &startedAt, &finishedAt, &r.ActionID); err != nil {
		return nil, err
	}
	r.Status = model.CheckRunStatus(status)
	if exitCode.Valid {
		code := int(exitCode.Int64)
		r.ExitCode = &code
	}
	r.OutputTruncated = truncated != 0
	r.CreatedAt = fromMillis(createdAt)
	r.StartedAt = timePtrFromNull(startedAt)
	r.FinishedAt = timePtrFromNull(finishedAt)
	return &r, nil
}
