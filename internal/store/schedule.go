package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const scheduleColumns = `id, name, prompt,
	COALESCE(template_id, ''), COALESCE(repo_path, ''), COALESCE(agent_kind, ''),
	worktree, interval_minutes, enabled, next_run_at, last_run_at,
	COALESCE(last_task_id, ''), created_at, updated_at, COALESCE(project_id, ''),
	COALESCE(agent_model, ''), COALESCE(agent_effort, ''), kind,
	COALESCE(times, ''), COALESCE(weekdays, ''), COALESCE(timezone, ''),
	missed_run, skipped_count, skipped_since, COALESCE(blocked_by_task_id, ''),
	skip_alerted_at, permission_mode, kept_settings, paused_reason`

// CreateSchedule inserts a recurring task definition. A missing id is
// generated and CreatedAt/UpdatedAt default to now. An interval schedule's
// NextRunAt defaults to now + interval_minutes so it fires once per interval
// instead of immediately; a calendar schedule's next run is the
// orchestrator's to compute. An empty kind is "interval" and an empty
// missed_run "skip". Enabled is stored as supplied; the orchestrator applies
// the user-facing default (true).
func (s *Store) CreateSchedule(ctx context.Context, sched model.Schedule) (*model.Schedule, error) {
	if sched.ID == "" {
		id, err := newID("sch")
		if err != nil {
			return nil, wrap("create schedule", err)
		}
		sched.ID = id
	}
	if err := validateSchedule(sched); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if sched.CreatedAt.IsZero() {
		sched.CreatedAt = now
	}
	if sched.UpdatedAt.IsZero() {
		sched.UpdatedAt = sched.CreatedAt
	}
	if sched.NextRunAt == nil && sched.Kind != model.ScheduleCalendar {
		next := now.Add(time.Duration(sched.IntervalMinutes) * time.Minute)
		sched.NextRunAt = &next
	}
	kept, err := encodeKept(sched.KeptSettings)
	if err != nil {
		return nil, wrapID("create schedule", sched.ID, err)
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO schedule (id, name, prompt, template_id,
		                      repo_path, agent_kind, worktree, interval_minutes,
		                      enabled, next_run_at, last_run_at, last_task_id,
		                      created_at, updated_at, project_id,
		                      agent_model, agent_effort, kind, times, weekdays,
		                      timezone, missed_run, permission_mode, kept_settings)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sched.ID, sched.Name, sched.Prompt,
		nullString(sched.TemplateID), nullString(sched.RepoPath),
		nullString(sched.AgentKind), boolInt(sched.Worktree),
		sched.IntervalMinutes, boolInt(sched.Enabled),
		millisPtr(sched.NextRunAt), millisPtr(sched.LastRunAt),
		nullString(sched.LastTaskID), toMillis(sched.CreatedAt),
		toMillis(sched.UpdatedAt), nullString(sched.ProjectID),
		nullString(sched.AgentModel), nullString(sched.AgentEffort),
		scheduleKind(sched.Kind), nullString(joinList(sched.Times)),
		nullString(joinList(sched.Weekdays)), nullString(sched.Timezone),
		scheduleMissedRun(sched.MissedRun), permissionModeOrCLI(sched.PermissionMode), kept); err != nil {
		return nil, wrapID("create schedule", sched.ID, err)
	}
	return s.GetSchedule(ctx, sched.ID)
}

// GetSchedule returns one schedule.
func (s *Store) GetSchedule(ctx context.Context, id string) (*model.Schedule, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+scheduleColumns+` FROM schedule WHERE id = ?`, id)
	sched, err := scanSchedule(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get schedule", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get schedule", id, err)
	}
	return sched, nil
}

// ListSchedules returns schedules ordered by name and id, scoped to one project
// when projectID is non-empty. Paused schedules are included; the list endpoint
// shows them alongside active work.
func (s *Store) ListSchedules(ctx context.Context, projectID string) ([]model.Schedule, error) {
	return listSchedules(ctx, s.db, projectID)
}

// UpdateSchedule replaces the mutable configuration of a schedule. Run state
// (last_run_at, last_task_id) is owned by the scheduler and is never changed
// here. next_run_at is written from the supplied value: the orchestrator
// recomputes it when the interval or enabled flag changes.
func (s *Store) UpdateSchedule(ctx context.Context, sched model.Schedule) (*model.Schedule, error) {
	if sched.ID == "" {
		return nil, errors.New("store: update schedule: id is required")
	}
	if err := validateSchedule(sched); err != nil {
		return nil, err
	}
	updatedAt := sched.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	kept, err := encodeKept(sched.KeptSettings)
	if err != nil {
		return nil, wrapID("update schedule", sched.ID, err)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE schedule
		SET name = ?, prompt = ?, template_id = ?,
		    repo_path = ?, agent_kind = ?, worktree = ?, interval_minutes = ?,
		    enabled = ?, next_run_at = ?, updated_at = ?,
		    project_id = CASE WHEN ? = '' THEN project_id ELSE ? END,
		    agent_model = ?, agent_effort = ?, kind = ?, times = ?,
		    weekdays = ?, timezone = ?, missed_run = ?, permission_mode = ?,
		    kept_settings = ?,
		    paused_reason = CASE WHEN ? = 1 THEN '' ELSE paused_reason END
		WHERE id = ?`,
		sched.Name, sched.Prompt,
		nullString(sched.TemplateID), nullString(sched.RepoPath),
		nullString(sched.AgentKind), boolInt(sched.Worktree),
		sched.IntervalMinutes, boolInt(sched.Enabled),
		millisPtr(sched.NextRunAt), toMillis(updatedAt),
		sched.ProjectID, sched.ProjectID,
		nullString(sched.AgentModel), nullString(sched.AgentEffort),
		scheduleKind(sched.Kind), nullString(joinList(sched.Times)),
		nullString(joinList(sched.Weekdays)), nullString(sched.Timezone),
		scheduleMissedRun(sched.MissedRun), permissionModeOrCLI(sched.PermissionMode),
		kept, boolInt(sched.Enabled), sched.ID)
	if err != nil {
		return nil, wrapID("update schedule", sched.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("update schedule", sched.ID, err)
	}
	if n == 0 {
		return nil, wrapID("update schedule", sched.ID, ErrNotFound)
	}
	return s.GetSchedule(ctx, sched.ID)
}

// DeleteSchedule removes a schedule. Tasks it created keep their history and
// their schedule_id reference; the reference simply becomes unresolved.
func (s *Store) DeleteSchedule(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM schedule WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete schedule", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("delete schedule", id, err)
	}
	if n == 0 {
		return wrapID("delete schedule", id, ErrNotFound)
	}
	return nil
}

// DueSchedules returns enabled schedules whose next occurrence is due at or
// before now. A null next_run_at is due immediately, which lets a schedule
// created by an older client (or resumed without a value) run on the next tick.
func (s *Store) DueSchedules(ctx context.Context, now time.Time) ([]model.Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+scheduleColumns+` FROM schedule
		WHERE enabled = 1 AND (next_run_at IS NULL OR next_run_at <= ?)
		ORDER BY next_run_at ASC, id ASC`, toMillis(now))
	if err != nil {
		return nil, wrap("due schedules", err)
	}
	defer rows.Close()
	return scanSchedules(rows, "due schedules")
}

// SetScheduleRun records the outcome of one occurrence. It is a narrow UPDATE
// so a concurrent configuration edit cannot be rolled back by the scheduler.
// A created task ends any skip streak, so the streak columns are cleared.
func (s *Store) SetScheduleRun(ctx context.Context, id string, lastRunAt time.Time, nextRunAt *time.Time, lastTaskID string) error {
	if id == "" {
		return errors.New("store: set schedule run: id is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE schedule
		SET last_run_at = ?, next_run_at = ?, last_task_id = ?, updated_at = ?,
		    skipped_count = 0, skipped_since = NULL, blocked_by_task_id = NULL,
		    skip_alerted_at = NULL
		WHERE id = ?`,
		millisPtr(&lastRunAt), millisPtr(nextRunAt), nullString(lastTaskID),
		toMillis(time.Now().UTC()), id)
	if err != nil {
		return wrapID("set schedule run", id, err)
	}
	return scheduleRowsAffected(res, "set schedule run", id)
}

// RecordScheduleSkip records one due occurrence skipped because taskID, the
// schedule's previous task, is still live, and advances next_run_at. Skips
// behind the same task extend the streak: skipped_count grows and
// skipped_since keeps the due time of the first one. A skip behind another
// task starts a new streak at 1 from due, with no alert sent. One UPDATE, so
// the count cannot lose an increment; it returns the row as written.
func (s *Store) RecordScheduleSkip(ctx context.Context, id, taskID string, due time.Time, nextRunAt *time.Time) (*model.Schedule, error) {
	if id == "" || taskID == "" {
		return nil, errors.New("store: record schedule skip: id and task id are required")
	}
	dueMillis := toMillis(due)
	res, err := s.db.ExecContext(ctx, `
		UPDATE schedule
		SET skipped_since = CASE WHEN blocked_by_task_id IS ?1
		                         THEN COALESCE(skipped_since, ?2) ELSE ?2 END,
		    skipped_count = CASE WHEN blocked_by_task_id IS ?1
		                         THEN skipped_count + 1 ELSE 1 END,
		    skip_alerted_at = CASE WHEN blocked_by_task_id IS ?1
		                           THEN skip_alerted_at ELSE NULL END,
		    blocked_by_task_id = ?1,
		    next_run_at = ?3, updated_at = ?4
		WHERE id = ?5`,
		taskID, dueMillis, millisPtr(nextRunAt), toMillis(time.Now().UTC()), id)
	if err != nil {
		return nil, wrapID("record schedule skip", id, err)
	}
	if err := scheduleRowsAffected(res, "record schedule skip", id); err != nil {
		return nil, err
	}
	return s.GetSchedule(ctx, id)
}

// ClaimScheduleSkipAlert stamps skip_alerted_at on the streak behind taskID
// if no alert was sent for it yet. It reports whether this call claimed it,
// so the schedule_blocked notification goes out once per blocking task even
// across restarts.
func (s *Store) ClaimScheduleSkipAlert(ctx context.Context, id, taskID string, at time.Time) (bool, error) {
	if id == "" || taskID == "" {
		return false, errors.New("store: claim schedule skip alert: id and task id are required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE schedule SET skip_alerted_at = ?
		WHERE id = ? AND blocked_by_task_id = ? AND skip_alerted_at IS NULL`,
		toMillis(at), id, taskID)
	if err != nil {
		return false, wrapID("claim schedule skip alert", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("claim schedule skip alert", id, err)
	}
	return n == 1, nil
}

// SetScheduleEnabled pauses or resumes a schedule. Resuming also clears why
// the upgrade paused it; no other field changes. Resume next-run computation belongs to the orchestrator.
func (s *Store) SetScheduleEnabled(ctx context.Context, id string, enabled bool) error {
	if id == "" {
		return errors.New("store: set schedule enabled: id is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE schedule
		SET enabled = ?1, updated_at = ?2,
		    paused_reason = CASE WHEN ?1 = 1 THEN '' ELSE paused_reason END
		WHERE id = ?3`,
		boolInt(enabled), toMillis(time.Now().UTC()), id)
	if err != nil {
		return wrapID("set schedule enabled", id, err)
	}
	return scheduleRowsAffected(res, "set schedule enabled", id)
}

// SetScheduleNextRun advances (or clears, with a nil value) the due time
// without changing run history. The scheduler uses it for skipped occurrences
// and failed task creation, and resume uses it to avoid an immediate hot run.
func (s *Store) SetScheduleNextRun(ctx context.Context, id string, next *time.Time) error {
	if id == "" {
		return errors.New("store: set schedule next run: id is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE schedule SET next_run_at = ?, updated_at = ? WHERE id = ?`,
		millisPtr(next), toMillis(time.Now().UTC()), id)
	if err != nil {
		return wrapID("set schedule next run", id, err)
	}
	return scheduleRowsAffected(res, "set schedule next run", id)
}

// CountSchedules returns the total number of schedules for settings.
func (s *Store) CountSchedules(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schedule`).Scan(&count); err != nil {
		return 0, wrap("count schedules", err)
	}
	return count, nil
}

// validateSchedule enforces the store-level invariants: a name, a prompt, a
// known kind with its cadence (an interval of at least one minute, or a
// calendar's times and timezone) and a known missed-run policy. Parsing times
// and zones, and template validation, are the orchestrator's job.
func validateSchedule(sched model.Schedule) error {
	if strings.TrimSpace(sched.Name) == "" {
		return errors.New("store: schedule: name is required")
	}
	if strings.TrimSpace(sched.Prompt) == "" {
		return errors.New("store: schedule: prompt is required")
	}
	switch scheduleKind(sched.Kind) {
	case model.ScheduleInterval:
		if sched.IntervalMinutes < 1 {
			return errors.New("store: schedule: interval_minutes must be >= 1")
		}
	case model.ScheduleCalendar:
		if len(sched.Times) == 0 || strings.TrimSpace(sched.Timezone) == "" {
			return errors.New("store: schedule: a calendar schedule needs times and a timezone")
		}
	default:
		return fmt.Errorf("store: schedule: unknown kind %q", sched.Kind)
	}
	switch scheduleMissedRun(sched.MissedRun) {
	case model.ScheduleMissedSkip, model.ScheduleMissedRunOnce:
	default:
		return fmt.Errorf("store: schedule: unknown missed_run %q", sched.MissedRun)
	}
	return nil
}

func listSchedules(ctx context.Context, q sqlQueryer, projectID string) ([]model.Schedule, error) {
	query := `SELECT ` + scheduleColumns + ` FROM schedule`
	var args []any
	if projectID != "" {
		query += ` WHERE project_id = ?`
		args = append(args, projectID)
	}
	query += ` ORDER BY name ASC, id ASC`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list schedules", err)
	}
	defer rows.Close()
	return scanSchedules(rows, "list schedules")
}

func scanSchedules(rows *sql.Rows, operation string) ([]model.Schedule, error) {
	out := make([]model.Schedule, 0)
	for rows.Next() {
		sched, err := scanSchedule(rows)
		if err != nil {
			return nil, wrap(operation, err)
		}
		out = append(out, *sched)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap(operation, err)
	}
	return out, nil
}

func scanSchedule(sc rowScanner) (*model.Schedule, error) {
	var (
		sched     model.Schedule
		worktree  int
		enabled   int
		nextRun   sql.NullInt64
		lastRun   sql.NullInt64
		createdAt int64
		updatedAt int64
		times     string
		weekdays  string
		skipped   sql.NullInt64
		alerted   sql.NullInt64
		kept      sql.NullString
	)
	if err := sc.Scan(&sched.ID, &sched.Name, &sched.Prompt,
		&sched.TemplateID, &sched.RepoPath, &sched.AgentKind, &worktree,
		&sched.IntervalMinutes, &enabled, &nextRun, &lastRun,
		&sched.LastTaskID, &createdAt, &updatedAt, &sched.ProjectID,
		&sched.AgentModel, &sched.AgentEffort, &sched.Kind, &times, &weekdays,
		&sched.Timezone, &sched.MissedRun, &sched.SkippedCount, &skipped,
		&sched.BlockedByTaskID, &alerted, &sched.PermissionMode, &kept, &sched.PausedReason); err != nil {
		return nil, err
	}
	settings, err := decodeKept(kept)
	if err != nil {
		return nil, err
	}
	sched.KeptSettings = settings
	sched.Times = splitList(times)
	sched.Weekdays = splitList(weekdays)
	sched.Worktree = worktree != 0
	sched.Enabled = enabled != 0
	sched.NextRunAt = timePtrFromNull(nextRun)
	sched.LastRunAt = timePtrFromNull(lastRun)
	sched.SkippedSince = timePtrFromNull(skipped)
	sched.SkipAlertedAt = timePtrFromNull(alerted)
	sched.CreatedAt = fromMillis(createdAt)
	sched.UpdatedAt = fromMillis(updatedAt)
	return &sched, nil
}

func scheduleRowsAffected(res sql.Result, operation, id string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID(operation, id, err)
	}
	if n == 0 {
		return wrapID(operation, id, ErrNotFound)
	}
	return nil
}

// scheduleKind maps an empty kind to the interval default.
func scheduleKind(kind string) string {
	if kind == "" {
		return model.ScheduleInterval
	}
	return kind
}

// scheduleMissedRun maps an empty policy to the skip default.
func scheduleMissedRun(policy string) string {
	if policy == "" {
		return model.ScheduleMissedSkip
	}
	return policy
}

// joinList stores a short string list ("02:00,14:30"); its items never
// contain commas.
func joinList(items []string) string {
	return strings.Join(items, ",")
}

// splitList reads a joinList value; an empty value is nil.
func splitList(value string) []string {
	if value == "" {
		return nil
	}
	return strings.Split(value, ",")
}
