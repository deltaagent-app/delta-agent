package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Schedules of private Agent threads (migration 0099): private rows of the
// thread, read and written through its owner like its messages. A run is a
// turn of the thread; agent_turn_schedule marks it. Starting or skipping an
// occurrence and moving the schedule past it are one transaction, so a
// crash never runs an occurrence twice.

var (
	ErrSchedulesFull = errors.New("the most schedules a person can have")
	// ErrScheduleMoved: the schedule was changed, switched off or run since
	// it was read as due.
	ErrScheduleMoved = errors.New("schedule changed since it was read")
)

const agentScheduleCols = `s.id, s.thread_id, t.title, t.archived, s.question, s.output, s.weekdays_json, s.times_json,
	s.timezone, s.missed_run, s.enabled, s.notify, s.notify_text, s.failures, s.report_id, s.next_run_at,
	s.created_at, s.updated_at`

func scanAgentSchedule(row rowScanner, extra ...any) (model.AgentSchedule, error) {
	var s model.AgentSchedule
	var weekdays, times string
	var next, created, updated int64
	err := row.Scan(append([]any{&s.ID, &s.ThreadID, &s.ThreadTitle, &s.ThreadArchived, &s.Question, &s.Output, &weekdays,
		&times, &s.Timezone, &s.MissedRun, &s.Enabled, &s.Notify, &s.NotifyText, &s.Failures, &s.ReportID,
		&next, &created, &updated}, extra...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	if err != nil {
		return s, err
	}
	if err := errors.Join(json.Unmarshal([]byte(weekdays), &s.Weekdays), json.Unmarshal([]byte(times), &s.Times)); err != nil {
		return s, wrapID("read Agent schedule", s.ID, err)
	}
	s.Stopped = !s.Enabled && s.Failures >= model.AgentScheduleMaxFailures
	s.NextRunAt, s.CreatedAt, s.UpdatedAt = fromMillis(next), fromMillis(created), fromMillis(updated)
	return s, nil
}

const turnScheduleCols = `r.schedule_id, r.due_at, r.missed, r.report_id, r.revision`

func scanTurnSchedule(row rowScanner, extra ...any) (model.TurnSchedule, error) {
	var r model.TurnSchedule
	var due int64
	err := row.Scan(append([]any{&r.ScheduleID, &due, &r.Missed, &r.ReportID, &r.Revision}, extra...)...)
	if due != 0 {
		at := fromMillis(due)
		r.DueAt = &at
	}
	return r, err
}

// lastAgentRun is the schedule's newest run, nil before the first.
func lastAgentRun(ctx context.Context, tx *sql.Tx, scheduleID string) (*model.AgentScheduleRun, error) {
	var run model.AgentScheduleRun
	var at int64
	var account string
	r, err := scanTurnSchedule(tx.QueryRowContext(ctx, `SELECT `+turnScheduleCols+`, m.seq, m.state, m.failure, m.created_at, coalesce(m.run_json, '')
		FROM agent_turn_schedule r JOIN agent_message m ON m.thread_id = r.thread_id AND m.seq = r.turn
		WHERE r.schedule_id = ? ORDER BY r.turn DESC LIMIT 1`, scheduleID), &run.Turn, &run.State, &run.Failure, &at, &account)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err == nil && account != "" {
		err = json.Unmarshal([]byte(account), &run.Run)
	}
	if err != nil {
		return nil, err
	}
	run.TurnSchedule, run.At = r, fromMillis(at)
	return &run, nil
}

// ListAgentSchedules returns the owner's schedules, oldest first: those of
// one thread, or of all their threads for "".
func (s *Store) ListAgentSchedules(ctx context.Context, owner, threadID string) ([]model.AgentSchedule, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if threadID != "" {
		if _, err := ownedThread(ctx, tx, owner, threadID); err != nil {
			return nil, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+agentScheduleCols+` FROM agent_schedule s
		JOIN agent_thread t ON t.id = s.thread_id
		WHERE t.owner_user_id IS ? AND (? = '' OR t.id = ?) ORDER BY s.created_at, s.id`,
		threadUser(owner), threadID, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AgentSchedule{}
	for rows.Next() {
		sched, err := scanAgentSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sched)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].LastRun, err = lastAgentRun(ctx, tx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func threadSchedule(ctx context.Context, tx *sql.Tx, id, scheduleID string) (model.AgentSchedule, error) {
	sched, err := scanAgentSchedule(tx.QueryRowContext(ctx, `SELECT `+agentScheduleCols+` FROM agent_schedule s
		JOIN agent_thread t ON t.id = s.thread_id WHERE s.thread_id = ? AND s.id = ?`, id, scheduleID))
	if err == nil {
		sched.LastRun, err = lastAgentRun(ctx, tx, sched.ID)
	}
	return sched, err
}

// GetAgentSchedule returns one schedule of the owner's thread.
func (s *Store) GetAgentSchedule(ctx context.Context, owner, id, scheduleID string) (*model.AgentSchedule, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := ownedThread(ctx, tx, owner, id); err != nil {
		return nil, err
	}
	sched, err := threadSchedule(ctx, tx, id, scheduleID)
	if err != nil {
		return nil, err
	}
	return &sched, nil
}

// scheduleValues are the columns a person sets, in the order the writes
// below name them.
func scheduleValues(in model.AgentSchedule) ([]any, error) {
	weekdays, err := json.Marshal(in.Weekdays)
	if err != nil {
		return nil, err
	}
	times, err := json.Marshal(in.Times)
	if err != nil {
		return nil, err
	}
	return []any{in.Question, in.Output, string(weekdays), string(times), in.Timezone, in.MissedRun,
		in.Enabled, in.Notify, in.NotifyText, in.Failures, toMillis(in.NextRunAt)}, nil
}

// CreateAgentSchedule adds a schedule to the owner's active thread; limit
// is the most they may have over all their threads.
func (s *Store) CreateAgentSchedule(ctx context.Context, owner, id string, in model.AgentSchedule, limit int) (*model.AgentSchedule, error) {
	scheduleID, err := newID("ags")
	if err != nil {
		return nil, err
	}
	values, err := scheduleValues(in)
	if err != nil {
		return nil, err
	}
	var out model.AgentSchedule
	_, _, err = s.changeThread(ctx, owner, id, "schedule.created", func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		if t.Archived {
			return false, ErrThreadConflict
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM agent_schedule s JOIN agent_thread t ON t.id = s.thread_id
			WHERE t.owner_user_id IS ?`, threadUser(owner)).Scan(&n); err != nil {
			return false, err
		}
		if n >= limit {
			return false, ErrSchedulesFull
		}
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_schedule(id, thread_id, question, output, weekdays_json,
			times_json, timezone, missed_run, enabled, notify, notify_text, failures, next_run_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			append(append([]any{scheduleID, id}, values...), now, now)...); err != nil {
			return false, err
		}
		var err error
		out, err = threadSchedule(ctx, tx, id, scheduleID)
		return err == nil, err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateAgentSchedule changes a schedule of the owner's thread as change
// edits it, on the row as it is now.
func (s *Store) UpdateAgentSchedule(ctx context.Context, owner, id, scheduleID string,
	change func(*model.AgentSchedule) error) (*model.AgentSchedule, error) {
	var out model.AgentSchedule
	_, _, err := s.changeThread(ctx, owner, id, "schedule.updated", func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		sched, err := threadSchedule(ctx, tx, id, scheduleID)
		if err != nil {
			return false, err
		}
		if err := change(&sched); err != nil {
			return false, err
		}
		values, err := scheduleValues(sched)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_schedule SET question=?, output=?, weekdays_json=?, times_json=?,
			timezone=?, missed_run=?, enabled=?, notify=?, notify_text=?, failures=?, next_run_at=?, updated_at=?
			WHERE id=?`, append(values, time.Now().UnixMilli(), scheduleID)...); err != nil {
			return false, err
		}
		out, err = threadSchedule(ctx, tx, id, scheduleID)
		return err == nil, err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteAgentSchedule erases a schedule of the owner's thread. The turns
// and the report it made stay.
func (s *Store) DeleteAgentSchedule(ctx context.Context, owner, id, scheduleID string) error {
	_, _, err := s.writeThread(ctx, s.erase, owner, id, "schedule.deleted", func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, `DELETE FROM agent_schedule WHERE thread_id = ? AND id = ?`, id, scheduleID)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			err = ErrNotFound
		}
		return err == nil, err
	})
	return err
}

// DueAgentSchedule is a schedule whose next run has come, with its owner.
type DueAgentSchedule struct {
	Owner string
	model.AgentSchedule
}

// DueAgentSchedules returns every person's enabled schedules due at now, in
// the order they came due. Only the scheduler reads across owners.
func (s *Store) DueAgentSchedules(ctx context.Context, now time.Time) ([]DueAgentSchedule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentScheduleCols+`, coalesce(t.owner_user_id, ?) FROM agent_schedule s
		JOIN agent_thread t ON t.id = s.thread_id
		WHERE s.enabled = 1 AND s.next_run_at <= ? ORDER BY s.next_run_at, s.id`, model.ActorOperator, toMillis(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DueAgentSchedule
	for rows.Next() {
		var d DueAgentSchedule
		if d.AgentSchedule, err = scanAgentSchedule(rows, &d.Owner); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ScheduledRun is one run of a schedule to start or skip.
type ScheduledRun struct {
	ScheduleID string
	// Due is the occurrence and Next where the schedule moves; both are
	// zero for a run started by hand, which moves nothing.
	Due, Next time.Time
	// Was is the next_run_at the schedule was read with.
	Was time.Time
	// Missed counts the earlier occurrences the run stands for.
	Missed int
	// Skip is why the run is skipped, "" to start it.
	Skip string
}

// moveSchedule moves the schedule past the occurrence, unless it changed
// since it was read as due.
func moveSchedule(ctx context.Context, tx *sql.Tx, scheduleID string, was, next time.Time) error {
	res, err := tx.ExecContext(ctx, `UPDATE agent_schedule SET next_run_at = ? WHERE id = ? AND enabled = 1 AND next_run_at = ?`,
		toMillis(next), scheduleID, toMillis(was))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrScheduleMoved)
	}
	return nil
}

// AdvanceAgentSchedule moves a schedule past an occurrence that leaves no
// trace in the thread: its thread is archived.
func (s *Store) AdvanceAgentSchedule(ctx context.Context, scheduleID string, was, next time.Time) error {
	return s.withSecureDelete(ctx, func(tx *sql.Tx) error { return moveSchedule(ctx, tx, scheduleID, was, next) })
}

// StartScheduledTurn opens the turn of a run, pending or skipped, and
// moves its schedule. ErrThreadConflict means a turn is running in the
// thread (or it is archived): the occurrence stays due.
func (s *Store) StartScheduledTurn(ctx context.Context, owner, id, clientID string, run ScheduledRun) (model.AgentMessage, error) {
	var m model.AgentMessage
	kind, state := "schedule.started", model.TurnPending
	if run.Skip != "" {
		kind, state = "schedule.skipped", model.TurnFailed
	}
	_, _, err := s.changeThread(ctx, owner, id, kind, func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		if t.Archived {
			return false, ErrThreadConflict
		}
		sched, err := threadSchedule(ctx, tx, id, run.ScheduleID)
		if err != nil {
			return false, err
		}
		var due int64
		if !run.Next.IsZero() {
			if err := moveSchedule(ctx, tx, run.ScheduleID, run.Was, run.Next); err != nil {
				return false, err
			}
			due = toMillis(run.Due)
		}
		if m, err = insertOpener(ctx, tx, id, clientID, sched.Question, state, run.Skip); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_turn_schedule(thread_id, turn, schedule_id, due_at, missed)
			VALUES (?, ?, ?, ?, ?)`, id, m.Seq, run.ScheduleID, due, run.Missed); err != nil {
			return false, err
		}
		if run.Skip != "" && model.AgentSkipCounts(run.Skip) {
			return true, countScheduleRun(ctx, tx, id, m.Seq, state)
		}
		return true, nil
	})
	return m, err
}

// countScheduleRun counts how a scheduled turn ended for its schedule: an
// answer clears the failures in a row, a failure adds one and switches the
// schedule off at the limit, a stop by the person says nothing. Any other
// turn has no row here and changes nothing.
func countScheduleRun(ctx context.Context, tx *sql.Tx, id string, turn int64, state string) error {
	const of = ` WHERE id = (SELECT schedule_id FROM agent_turn_schedule WHERE thread_id = ? AND turn = ?)`
	var err error
	switch state {
	case model.TurnCompleted:
		_, err = tx.ExecContext(ctx, `UPDATE agent_schedule SET failures = 0`+of, id, turn)
	case model.TurnFailed:
		_, err = tx.ExecContext(ctx, `UPDATE agent_schedule SET failures = failures + 1,
			enabled = CASE WHEN failures + 1 >= ? THEN 0 ELSE enabled END`+of, model.AgentScheduleMaxFailures, id, turn)
	}
	return err
}

// TurnSchedules reads which turns of the owner's thread a schedule made.
func (s *Store) TurnSchedules(ctx context.Context, owner, id string) (map[int64]*model.TurnSchedule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+turnScheduleCols+`, r.turn FROM agent_turn_schedule r
		JOIN agent_thread t ON t.id = r.thread_id WHERE t.owner_user_id IS ? AND t.id = ?`, threadUser(owner), id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]*model.TurnSchedule{}
	for rows.Next() {
		var turn int64
		r, err := scanTurnSchedule(rows, &turn)
		if err != nil {
			return nil, err
		}
		out[turn] = &r
	}
	return out, rows.Err()
}

// ScheduleReportRoom reports whether a run of the schedule can save its
// report: as the next revision of its own report, or as a new one while the
// thread holds fewer than limit. busy is set while a job writes the report.
func (s *Store) ScheduleReportRoom(ctx context.Context, owner, id, scheduleID string, limit, revisions int) (reportID string, busy bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	if _, err := ownedThread(ctx, tx, owner, id); err != nil {
		return "", false, err
	}
	r, err := scheduleReport(ctx, tx, id, scheduleID, limit, revisions)
	return r.ID, r.Job != nil && r.Job.State == "pending", err
}

// scheduleReport is the report a schedule writes to: its own while that
// exists and takes another revision, else the zero row for a new one.
// ErrReportsFull when the thread has no room for one.
func scheduleReport(ctx context.Context, tx *sql.Tx, id, scheduleID string, limit, revisions int) (reportRow, error) {
	var reportID string
	err := tx.QueryRowContext(ctx, `SELECT report_id FROM agent_schedule WHERE thread_id = ? AND id = ?`, id, scheduleID).Scan(&reportID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return reportRow{}, err
	}
	if reportID != "" {
		r, err := threadReport(ctx, tx, id, reportID)
		if err == nil && r.Revisions < revisions {
			return r, nil
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return reportRow{}, err
		}
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM agent_report WHERE thread_id = ?`, id).Scan(&n); err != nil {
		return reportRow{}, err
	}
	if n >= limit {
		return reportRow{}, ErrReportsFull
	}
	return reportRow{}, nil
}

// ScheduledReport is the report a scheduled turn wrote.
type ScheduledReport struct {
	Title    string
	Sections []model.ReportSection
	Basis    model.ReportBasis
	// Limit is the most reports a thread holds, Revisions the most
	// revisions of one and MaxBytes the size of its sections.
	Limit, Revisions, MaxBytes int
}

// SettleScheduledReport completes a scheduled turn with its report: the
// answer, the revision and the marks on the turn and its schedule are one
// transaction. ErrReportsFull and ErrReportTooLong leave the turn pending.
func (s *Store) SettleScheduledReport(ctx context.Context, owner, id string, turn int64, answer string,
	rec TurnRecord, rep ScheduledReport) (bool, error) {
	newReport, err := newID("rpt")
	if err != nil {
		return false, err
	}
	_, changed, err := s.settleThreadTurn(ctx, owner, id, turn, model.TurnCompleted, answer, "", rec, func(tx *sql.Tx) error {
		var scheduleID string
		if err := tx.QueryRowContext(ctx, `SELECT schedule_id FROM agent_turn_schedule WHERE thread_id = ? AND turn = ?`,
			id, turn).Scan(&scheduleID); err != nil {
			return err
		}
		r, err := scheduleReport(ctx, tx, id, scheduleID, rep.Limit, rep.Revisions)
		if err != nil {
			return err
		}
		if r.ID == "" {
			r.ID = newReport
			now := time.Now().UnixMilli()
			if _, err := tx.ExecContext(ctx, `INSERT INTO agent_report(id, thread_id, client_id, title, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?)`, r.ID, id, "schedule:"+r.ID, rep.Title, now, now); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `UPDATE agent_report SET title = ? WHERE id = ?`, rep.Title, r.ID); err != nil {
			return err
		}
		rev := model.ReportContent{
			ReportRevision: model.ReportRevision{Number: r.Revisions + 1, Kind: model.ReportGenerated, Usage: rec.Usage, Run: rec.Run},
			Sections:       rep.Sections, Basis: rep.Basis,
		}
		if err := insertRevision(ctx, tx, id, r.ID, rev, rep.MaxBytes); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_turn_schedule SET report_id = ?, revision = ? WHERE thread_id = ? AND turn = ?`,
			r.ID, rev.Number, id, turn); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE agent_schedule SET report_id = ? WHERE id = ?`, r.ID, scheduleID)
		return err
	})
	return changed, err
}

// EndedScheduledTurn is a scheduled turn that ended, to announce.
type EndedScheduledTurn struct {
	Owner, ThreadID string
	Turn            int64
	State, Failure  string
	model.TurnSchedule
	// Output, Notify and NotifyText are the schedule's now; all zero for a
	// schedule deleted meanwhile.
	Output             string
	Notify, NotifyText bool
	// Stopped is set when the schedule is off after failing.
	Stopped bool
	// Answer is the turn's reply.
	Answer string
	// AgentKind is the agent CLI it ran on; empty when it never got that far.
	AgentKind string
}

// TakeEndedScheduledTurns returns the scheduled turns that ended and were
// not announced yet, and marks them announced: each is returned once.
func (s *Store) TakeEndedScheduledTurns(ctx context.Context) ([]EndedScheduledTurn, error) {
	const open = `agent_turn_schedule r JOIN agent_message m ON m.thread_id = r.thread_id AND m.seq = r.turn
		WHERE r.announced = 0 AND m.state != 'pending'`
	// The common tick finds nothing and writes nothing.
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM `+open).Scan(&n); err != nil || n == 0 {
		return nil, err
	}
	var out []EndedScheduledTurn
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT `+turnScheduleCols+`, r.thread_id, r.turn, coalesce(t.owner_user_id, ?),
			m.state, m.failure, coalesce(s.output, ''), coalesce(s.notify, 0), coalesce(s.notify_text, 0),
			coalesce(s.enabled = 0 AND s.failures >= ?, 0), coalesce(a.content, ''),
			coalesce(json_extract(nullif(m.run_json, ''), '$.kind'), '')
			FROM agent_turn_schedule r
			JOIN agent_message m ON m.thread_id = r.thread_id AND m.seq = r.turn
			JOIN agent_thread t ON t.id = r.thread_id
			LEFT JOIN agent_schedule s ON s.id = r.schedule_id
			LEFT JOIN agent_message a ON a.thread_id = r.thread_id AND a.turn = r.turn AND a.role = 'assistant'
			WHERE r.announced = 0 AND m.state != 'pending' ORDER BY m.created_at, r.thread_id`,
			model.ActorOperator, model.AgentScheduleMaxFailures)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e EndedScheduledTurn
			e.TurnSchedule, err = scanTurnSchedule(rows, &e.ThreadID, &e.Turn, &e.Owner, &e.State, &e.Failure,
				&e.Output, &e.Notify, &e.NotifyText, &e.Stopped, &e.Answer, &e.AgentKind)
			if err != nil {
				return err
			}
			out = append(out, e)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, e := range out {
			if _, err := tx.ExecContext(ctx, `UPDATE agent_turn_schedule SET announced = 1 WHERE thread_id = ? AND turn = ?`,
				e.ThreadID, e.Turn); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
