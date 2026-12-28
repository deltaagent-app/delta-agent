package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Work sources of private Agent threads (migration 0091): the owner's
// selection and what each turn sent, plus the bounded reads a turn
// assembles from one project. Every read is scoped by project_id and a
// window [lo, hi); none returns a description, comment, message,
// transcript, checkout path, secret or connection.

// ThreadSources is the owner's selection on a thread, nil without one. A
// thread that is not owner's is ErrNotFound.
func (s *Store) ThreadSources(ctx context.Context, owner, id string) (*model.ThreadSources, error) {
	var raw sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT src.sources_json FROM agent_thread t
		LEFT JOIN agent_thread_source src ON src.thread_id = t.id
		WHERE t.owner_user_id IS ? AND t.id = ?`, threadUser(owner), id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil || !raw.Valid {
		return nil, err
	}
	var src model.ThreadSources
	if err := json.Unmarshal([]byte(raw.String), &src); err != nil {
		return nil, wrapID("read thread sources", id, err)
	}
	return &src, nil
}

// SetThreadSources replaces the owner's selection; nil or no projects
// clears it. An archived thread is a conflict. An unchanged selection is a
// read and emits no thread event.
func (s *Store) SetThreadSources(ctx context.Context, owner, id string, src *model.ThreadSources) (*model.AgentThread, bool, error) {
	var encoded string
	if src != nil && len(src.Projects) > 0 {
		b, err := json.Marshal(src)
		if err != nil {
			return nil, false, err
		}
		encoded = string(b)
	}
	return s.changeThread(ctx, owner, id, "sources.updated", func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		var current sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT sources_json FROM agent_thread_source WHERE thread_id = ?`, id).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if current.String == encoded {
			return false, nil
		}
		if t.Archived {
			return false, ErrThreadConflict
		}
		if encoded == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM agent_thread_source WHERE thread_id = ?`, id)
			return err == nil, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_thread_source(thread_id, sources_json, updated_at)
			VALUES (?, ?, ?) ON CONFLICT(thread_id) DO UPDATE SET sources_json = excluded.sources_json,
			updated_at = excluded.updated_at`, id, encoded, time.Now().UnixMilli())
		return err == nil, err
	})
}

// RecordTurnSources stores what a turn sent. The turn's opener must exist.
func (s *Store) RecordTurnSources(ctx context.Context, id string, turn int64, rec *model.TurnSources) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	// A private table: written with secure_delete on, like the thread.
	return s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO agent_turn_source(thread_id, turn, sources_json)
			SELECT thread_id, turn, ? FROM agent_message WHERE thread_id = ? AND seq = ? AND role = 'user'
			ON CONFLICT(thread_id, turn) DO UPDATE SET sources_json = excluded.sources_json`, string(b), id, turn)
		return err
	})
}

// TurnSources reads what each turn of the owner's thread sent, by turn.
func (s *Store) TurnSources(ctx context.Context, owner, id string) (map[int64]*model.TurnSources, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT src.turn, src.sources_json FROM agent_turn_source src
		JOIN agent_thread t ON t.id = src.thread_id
		WHERE t.owner_user_id IS ? AND t.id = ?`, threadUser(owner), id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]*model.TurnSources{}
	for rows.Next() {
		var turn int64
		var raw string
		if err := rows.Scan(&turn, &raw); err != nil {
			return nil, err
		}
		var rec model.TurnSources
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return nil, wrapID("read turn sources", id, err)
		}
		out[turn] = &rec
	}
	return out, rows.Err()
}

// SourceIssue is one issue a window touched: opened, closed or moved.
type SourceIssue struct {
	ID, Identifier, Title, Assignee string
	Status                          model.IssueStatus
	Priority                        int
	CreatedAt, UpdatedAt            time.Time
	CompletedAt                     *time.Time
}

// SourceChange is one status change of an issue or a task.
type SourceChange struct {
	RecordID, Ref, Title, From, To string
	At                             time.Time
}

// SourceIssues is a project's issue activity in a window.
type SourceIssues struct {
	// Opened counts issues created in the window; Done and Cancelled those
	// closed in it that are still closed (a reopened issue clears its
	// completion).
	Opened, Done, Cancelled int
	// Records are the issues opened, closed or moved in the window, most
	// recently updated first, at most the limit of RecordsTotal.
	Records      []SourceIssue
	RecordsTotal int
	// Changes are issue.status events in the window, newest first, at most
	// the limit of ChangesTotal.
	Changes      []SourceChange
	ChangesTotal int
}

// SourceIssues reads a project's issue activity in [lo, hi). Every issue the
// window touched has updated_at >= lo, which narrows the scans.
func (s *Store) SourceIssues(ctx context.Context, projectID string, lo, hi time.Time, limit int) (*SourceIssues, error) {
	from, to := toMillis(lo), toMillis(hi)
	out := &SourceIssues{Records: []SourceIssue{}, Changes: []SourceChange{}}
	err := s.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN created_at >= ? AND created_at < ? THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN completed_at >= ? AND completed_at < ? AND status = 'done' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN completed_at >= ? AND completed_at < ? AND status = 'cancelled' THEN 1 ELSE 0 END), 0)
		FROM issue WHERE project_id = ? AND updated_at >= ?`,
		from, to, from, to, from, to, projectID, from).Scan(&out.Opened, &out.Done, &out.Cancelled)
	if err != nil {
		return nil, wrapID("source issues", projectID, err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT i.id, COALESCE(p.prefix, ''), i.number, i.title, i.status,
		i.priority, i.assignee, i.created_at, i.updated_at, i.completed_at, COUNT(*) OVER ()
		FROM issue i LEFT JOIN issue_project p ON p.project_id = i.project_id
		WHERE i.project_id = ? AND i.updated_at >= ? AND (
			(i.created_at >= ? AND i.created_at < ?) OR (i.completed_at >= ? AND i.completed_at < ?) OR
			EXISTS (SELECT 1 FROM event e WHERE e.issue_id = i.id AND e.type = 'issue.status'
				AND e.created_at >= ? AND e.created_at < ?))
		ORDER BY i.updated_at DESC, i.id LIMIT ?`,
		projectID, from, from, to, from, to, from, to, limit)
	if err != nil {
		return nil, wrapID("source issues", projectID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			r                SourceIssue
			prefix, status   string
			number           int
			created, updated int64
			completed        sql.NullInt64
		)
		if err := rows.Scan(&r.ID, &prefix, &number, &r.Title, &status, &r.Priority, &r.Assignee,
			&created, &updated, &completed, &out.RecordsTotal); err != nil {
			return nil, wrapID("source issues", projectID, err)
		}
		r.Identifier = IssueIdentifier(prefix, number)
		r.Status = model.IssueStatus(status)
		r.CreatedAt, r.UpdatedAt = fromMillis(created), fromMillis(updated)
		r.CompletedAt = timePtrFromNull(completed)
		out.Records = append(out.Records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("source issues", projectID, err)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT i.id, COALESCE(p.prefix, ''), i.number, i.title, e.created_at,
		COALESCE(json_extract(e.payload, '$.from'), ''), COALESCE(json_extract(e.payload, '$.to'), ''),
		COUNT(*) OVER ()
		FROM issue i JOIN event e ON e.issue_id = i.id
		LEFT JOIN issue_project p ON p.project_id = i.project_id
		WHERE i.project_id = ? AND i.updated_at >= ? AND e.type = 'issue.status'
			AND e.created_at >= ? AND e.created_at < ?
		ORDER BY e.created_at DESC, e.id DESC LIMIT ?`, projectID, from, from, to, limit)
	if err != nil {
		return nil, wrapID("source issue changes", projectID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			c      SourceChange
			prefix string
			number int
			at     int64
		)
		if err := rows.Scan(&c.RecordID, &prefix, &number, &c.Title, &at, &c.From, &c.To, &out.ChangesTotal); err != nil {
			return nil, wrapID("source issue changes", projectID, err)
		}
		c.Ref, c.At = IssueIdentifier(prefix, number), fromMillis(at)
		out.Changes = append(out.Changes, c)
	}
	return out, wrapErr("source issue changes", projectID, rows.Err())
}

// SourceTask is one task a window touched: created or settled in it.
type SourceTask struct {
	ID, Title            string
	Status               model.TaskStatus
	CreatedAt, UpdatedAt time.Time
}

// SourceTasks is a project's task activity in a window.
type SourceTasks struct {
	// Created is Insights' outcome of the tasks created in the window, by
	// their status now.
	Created model.InsightOutcome
	// Records are the tasks created or settled in the window, most recently
	// updated first, at most the limit of RecordsTotal.
	Records      []SourceTask
	RecordsTotal int
	// Changes are the settled transitions (into review, waiting, done,
	// failed or stopped) in the window, newest first, at most the limit of
	// ChangesTotal, which counts every one: one change is one entry even
	// when it wrote two timeline rows.
	Changes      []SourceChange
	ChangesTotal int
}

// settledTaskSQL maps a timeline row of a task's transition to the status
// entered.
const settledTaskSQL = `CASE e.type WHEN 'task.done' THEN 'done' WHEN 'task.stopped' THEN 'stopped'
	ELSE COALESCE(json_extract(e.payload, '$.to'), '') END`

// settledTaskChangesCTE names a project's settled task transitions in
// [from, to) "settled", filtered and folded in SQL so the count covers
// every one, however many other timeline rows the window holds. A change
// made with a run writes task.status and then task.done or task.stopped
// (within a few seconds, nothing between): the task.status row, which
// carries the previous status, stands for both. A task.done or
// task.stopped row alone (no run, or its task.status before the window) is
// its own change. Arguments: project, from, from, to.
const settledTaskChangesCTE = `WITH c AS (
		SELECT t.id AS task_id, t.title, e.id AS event_id, e.type, e.created_at AS at,
			` + settledTaskSQL + ` AS to_status,
			CASE WHEN e.type = 'task.status' THEN COALESCE(json_extract(e.payload, '$.from'), '') ELSE '' END AS from_status
		FROM task t JOIN event e ON e.task_id = t.id
		WHERE t.project_id = ? AND t.updated_at >= ? AND e.created_at >= ? AND e.created_at < ?
			AND e.type IN ('task.status', 'task.done', 'task.stopped')),
	ordered AS (
		SELECT c.*, LAG(type) OVER w AS prev_type, LAG(to_status) OVER w AS prev_to, LAG(at) OVER w AS prev_at
		FROM c WINDOW w AS (PARTITION BY task_id ORDER BY at, event_id)),
	settled AS (
		SELECT * FROM ordered WHERE to_status IN ('review', 'waiting', 'done', 'failed', 'stopped')
			AND NOT (type != 'task.status' AND prev_type IS 'task.status' AND prev_to IS to_status
				AND at - prev_at <= 5000))`

// SourceTasks reads a project's task activity in [lo, hi). The outcome is
// Insights' query over one range. Task conversation text never leaves the
// store here: titles and statuses only.
func (s *Store) SourceTasks(ctx context.Context, projectID string, lo, hi time.Time, limit int) (*SourceTasks, error) {
	from, to := toMillis(lo), toMillis(hi)
	out := &SourceTasks{Records: []SourceTask{}, Changes: []SourceChange{}}
	window := []insightRange{{lo: from, hi: to}}
	outcomes, err := s.insightOutcomes(ctx, projectID, window, map[string]string{}, map[string]*model.InsightOutcome{})
	if err != nil {
		return nil, wrapID("source tasks", projectID, err)
	}
	out.Created = outcomes.Total
	args := []any{projectID, from, from, to}
	if err := s.db.QueryRowContext(ctx, settledTaskChangesCTE+` SELECT COUNT(*) FROM settled`, args...).Scan(&out.ChangesTotal); err != nil {
		return nil, wrapID("source task changes", projectID, err)
	}
	rows, err := s.db.QueryContext(ctx, settledTaskChangesCTE+` SELECT task_id, title, at, to_status, from_status
		FROM settled ORDER BY at DESC, event_id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, wrapID("source task changes", projectID, err)
	}
	for rows.Next() {
		var (
			c  SourceChange
			at int64
		)
		if err := rows.Scan(&c.RecordID, &c.Title, &at, &c.To, &c.From); err != nil {
			rows.Close()
			return nil, wrapID("source task changes", projectID, err)
		}
		c.Ref, c.At = c.RecordID, fromMillis(at)
		out.Changes = append(out.Changes, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, wrapID("source task changes", projectID, err)
	}

	rows, err = s.db.QueryContext(ctx, `SELECT t.id, t.title, t.status, t.created_at, t.updated_at, COUNT(*) OVER ()
		FROM task t
		WHERE t.project_id = ? AND t.updated_at >= ? AND (
			(t.created_at >= ? AND t.created_at < ?) OR
			EXISTS (SELECT 1 FROM event e WHERE e.task_id = t.id AND e.created_at >= ? AND e.created_at < ?
				AND e.type IN ('task.status', 'task.done', 'task.stopped')
				AND `+settledTaskSQL+` IN ('review', 'waiting', 'done', 'failed', 'stopped')))
		ORDER BY t.updated_at DESC, t.id LIMIT ?`, projectID, from, from, to, from, to, limit)
	if err != nil {
		return nil, wrapID("source tasks", projectID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			r                SourceTask
			status           string
			created, updated int64
		)
		if err := rows.Scan(&r.ID, &r.Title, &status, &created, &updated, &out.RecordsTotal); err != nil {
			return nil, wrapID("source tasks", projectID, err)
		}
		r.Status = model.TaskStatus(status)
		r.CreatedAt, r.UpdatedAt = fromMillis(created), fromMillis(updated)
		out.Records = append(out.Records, r)
	}
	return out, wrapErr("source tasks", projectID, rows.Err())
}

// SourceSpend is the spend of the runs started in [lo, hi), as Insights
// counts it (insightCost over one range), and how many of them are still
// active, whose usage is counted so far.
func (s *Store) SourceSpend(ctx context.Context, projectID string, lo, hi time.Time) (model.InsightSpend, int, error) {
	from, to := toMillis(lo), toMillis(hi)
	cost, err := s.insightCost(ctx, projectID, []insightRange{{lo: from, hi: to}}, map[string]string{})
	if err != nil {
		return model.InsightSpend{}, 0, wrapID("source spend", projectID, err)
	}
	var active int
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task t JOIN run r ON r.task_id = t.id
		WHERE t.project_id = ? AND t.updated_at >= ? AND r.status != 'ended' AND r.ended_at IS NULL
			AND COALESCE(r.started_at, r.last_activity_at) >= ? AND COALESCE(r.started_at, r.last_activity_at) < ?`,
		projectID, from, from, to).Scan(&active)
	if err != nil {
		return model.InsightSpend{}, 0, wrapID("source spend", projectID, err)
	}
	return cost.Total, active, nil
}

// wrapErr is wrapID that keeps a nil error nil.
func wrapErr(op, id string, err error) error {
	if err == nil {
		return nil
	}
	return wrapID(op, id, err)
}
