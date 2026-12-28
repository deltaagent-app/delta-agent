package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Reports are private rows of a thread (migration 0094): every read and
// write goes through the thread's owner, every write runs with
// secure_delete on (changeThread) and every deletion through erase.

var (
	ErrReportsFull   = errors.New("thread holds the most reports it can")
	ErrRevisionsFull = errors.New("report holds the most revisions it can")
	ErrReportBusy    = errors.New("report is being written")
	ErrReportStale   = errors.New("report has a newer revision")
	ErrReportTooLong = errors.New("report is too long")
)

const reportCols = `r.id, r.title, r.job, r.job_state, r.job_section, r.job_instruction, r.job_failure,
	coalesce(r.job_run_json,''), r.job_started_at, r.created_at, r.updated_at,
	(SELECT count(*) FROM agent_report_revision v WHERE v.report_id = r.id)`

func scanReport(row rowScanner) (model.AgentReport, error) {
	var r model.AgentReport
	var job model.ReportJob
	var run string
	var started, created, updated int64
	err := row.Scan(&r.ID, &r.Title, &job.Kind, &job.State, &job.Section, &job.Instruction, &job.Failure,
		&run, &started, &created, &updated, &r.Revisions)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err == nil && job.State == "failed" && run != "" {
		// Written with each failure; a later job's row still holds the last.
		err = json.Unmarshal([]byte(run), &job.Run)
	}
	if job.Kind != "" && job.State != "" {
		job.StartedAt = fromMillis(started)
		r.Job = &job
	}
	r.CreatedAt, r.UpdatedAt = fromMillis(created), fromMillis(updated)
	return r, err
}

// reportRow is a report with what its writes check.
type reportRow struct {
	model.AgentReport
	jobID string
}

func threadReport(ctx context.Context, tx *sql.Tx, id, reportID string) (reportRow, error) {
	var r reportRow
	var err error
	r.AgentReport, err = scanReport(tx.QueryRowContext(ctx, `SELECT `+reportCols+` FROM agent_report r
		WHERE r.thread_id = ? AND r.id = ?`, id, reportID))
	if err != nil {
		return r, err
	}
	err = tx.QueryRowContext(ctx, `SELECT job_id FROM agent_report WHERE id = ?`, reportID).Scan(&r.jobID)
	return r, err
}

// NewReport is a report to create with its first job, a generation.
type NewReport struct {
	ClientID, Title, JobID string
	// Limit is the most reports a thread holds.
	Limit int
}

// CreateReport adds a report to the owner's thread with a pending
// generation. A retry with a client_id the thread already used returns
// that report, unchanged, and false.
func (s *Store) CreateReport(ctx context.Context, owner, id string, in NewReport) (*model.AgentReport, bool, error) {
	reportID, err := newID("rpt")
	if err != nil {
		return nil, false, err
	}
	var out model.AgentReport
	_, created, err := s.changeThread(ctx, owner, id, "report.created", func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		var err error
		out, err = scanReport(tx.QueryRowContext(ctx, `SELECT `+reportCols+` FROM agent_report r
			WHERE r.thread_id = ? AND r.client_id = ?`, id, in.ClientID))
		if err == nil || !errors.Is(err, ErrNotFound) {
			return false, err
		}
		if t.Archived {
			return false, ErrThreadConflict
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM agent_report WHERE thread_id = ?`, id).Scan(&n); err != nil {
			return false, err
		}
		if n >= in.Limit {
			return false, ErrReportsFull
		}
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_report(id, thread_id, client_id, title,
			job, job_id, job_state, job_started_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?)`,
			reportID, id, in.ClientID, in.Title, model.ReportJobGenerate, in.JobID, now, now, now); err != nil {
			return false, err
		}
		r, err := threadReport(ctx, tx, id, reportID)
		out = r.AgentReport
		return err == nil, err
	})
	if err != nil {
		return nil, false, err
	}
	return &out, created, nil
}

// ReportByClient returns the owner's report of a thread that a create with
// clientID made, or ErrNotFound.
func (s *Store) ReportByClient(ctx context.Context, owner, id, clientID string) (*model.AgentReport, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := ownedThread(ctx, tx, owner, id); err != nil {
		return nil, err
	}
	r, err := scanReport(tx.QueryRowContext(ctx, `SELECT `+reportCols+` FROM agent_report r
		WHERE r.thread_id = ? AND r.client_id = ?`, id, clientID))
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// ClearReportJob takes a pending job no process runs any more, or a failed
// job's notice, off one of the owner's reports.
func (s *Store) ClearReportJob(ctx context.Context, owner, id, reportID string) (bool, error) {
	_, changed, err := s.changeThread(ctx, owner, id, "report.stopped", func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		r, err := threadReport(ctx, tx, id, reportID)
		if err != nil || r.Job == nil {
			return false, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE agent_report SET job='', job_id='', job_state='', job_section='',
			job_instruction='', job_failure='', job_started_at=0, updated_at=? WHERE id = ?`, time.Now().UnixMilli(), reportID)
		return err == nil, err
	})
	return changed, err
}

// ListReports returns the owner's reports of a thread, newest first.
func (s *Store) ListReports(ctx context.Context, owner, id string) ([]model.AgentReport, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := ownedThread(ctx, tx, owner, id); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+reportCols+` FROM agent_report r
		WHERE r.thread_id = ? ORDER BY r.created_at DESC, r.id DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AgentReport{}
	for rows.Next() {
		r, err := scanReport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetReport returns one of the owner's reports with a revision's content
// (the latest for 0) and its history, newest first. A revision the report
// does not have is ErrNotFound; a report without one has no content.
func (s *Store) GetReport(ctx context.Context, owner, id, reportID string, revision int) (*model.AgentReportView, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := ownedThread(ctx, tx, owner, id); err != nil {
		return nil, err
	}
	r, err := threadReport(ctx, tx, id, reportID)
	if err != nil {
		return nil, err
	}
	view := &model.AgentReportView{AgentReport: r.AgentReport, History: []model.ReportRevision{}}
	rows, err := tx.QueryContext(ctx, `SELECT number, kind, section, restored_from, coalesce(usage_json,''), coalesce(run_json,''), created_at
		FROM agent_report_revision WHERE report_id = ? ORDER BY number DESC`, reportID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v model.ReportRevision
		var usage, run string
		var created int64
		if err := rows.Scan(&v.Number, &v.Kind, &v.Section, &v.RestoredFrom, &usage, &run, &created); err != nil {
			return nil, err
		}
		if usage != "" {
			if err := json.Unmarshal([]byte(usage), &v.Usage); err != nil {
				return nil, wrapID("read report usage", reportID, err)
			}
		}
		if run != "" {
			if err := json.Unmarshal([]byte(run), &v.Run); err != nil {
				return nil, wrapID("read what a report ran on", reportID, err)
			}
		}
		v.CreatedAt = fromMillis(created)
		view.History = append(view.History, v)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if revision == 0 && len(view.History) == 0 {
		return view, nil
	}
	if revision == 0 {
		revision = view.History[0].Number
	}
	content, err := reportRevision(ctx, tx, reportID, revision)
	if err != nil {
		return nil, err
	}
	for _, v := range view.History {
		if v.Number == revision {
			content.ReportRevision = v
		}
	}
	view.Revision = content
	return view, nil
}

func reportRevision(ctx context.Context, tx *sql.Tx, reportID string, number int) (*model.ReportContent, error) {
	var sections, basis string
	err := tx.QueryRowContext(ctx, `SELECT sections_json, basis_json FROM agent_report_revision
		WHERE report_id = ? AND number = ?`, reportID, number).Scan(&sections, &basis)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out := &model.ReportContent{ReportRevision: model.ReportRevision{Number: number}}
	if err := json.Unmarshal([]byte(sections), &out.Sections); err != nil {
		return nil, wrapID("read report", reportID, err)
	}
	if err := json.Unmarshal([]byte(basis), &out.Basis); err != nil {
		return nil, wrapID("read report basis", reportID, err)
	}
	return out, nil
}

// insertRevision adds the next revision of a report and clears its job.
func insertRevision(ctx context.Context, tx *sql.Tx, id, reportID string, rev model.ReportContent, maxBytes int) error {
	sections, err := json.Marshal(rev.Sections)
	if err != nil {
		return err
	}
	if maxBytes > 0 && len(sections) > maxBytes {
		return ErrReportTooLong
	}
	basis, err := json.Marshal(rev.Basis)
	if err != nil {
		return err
	}
	usage, err := jsonOrNull(rev.Usage)
	if err != nil {
		return err
	}
	run, err := jsonOrNull(rev.Run)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_report_revision(report_id, thread_id, number, kind, section,
		restored_from, sections_json, basis_json, usage_json, run_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, reportID, id, rev.Number, rev.Kind, rev.Section, rev.RestoredFrom,
		string(sections), string(basis), usage, run, now); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE agent_report SET job='', job_id='', job_state='', job_section='',
		job_instruction='', job_failure='', job_started_at=0, updated_at=? WHERE id = ?`, now, reportID)
	return err
}

// ReportJobStart is a model call to start on a report.
type ReportJobStart struct {
	Kind, Section, Instruction, JobID string
	// Base is the revision the job starts from: it must still be the latest.
	Base int
	// Limit is the most revisions a report holds.
	Limit int
}

// StartReportJob marks a job pending on one of the owner's reports. The
// thread must be active, the report idle and Base its latest revision.
func (s *Store) StartReportJob(ctx context.Context, owner, id, reportID string, in ReportJobStart) (*model.AgentReport, error) {
	var out model.AgentReport
	_, _, err := s.changeThread(ctx, owner, id, "report.job", func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		if t.Archived {
			return false, ErrThreadConflict
		}
		r, err := threadReport(ctx, tx, id, reportID)
		if err != nil {
			return false, err
		}
		if r.Job != nil && r.Job.State == "pending" {
			return false, ErrReportBusy
		}
		if r.Revisions != in.Base {
			return false, ErrReportStale
		}
		if r.Revisions >= in.Limit {
			return false, ErrRevisionsFull
		}
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `UPDATE agent_report SET job=?, job_id=?, job_state='pending', job_section=?,
			job_instruction=?, job_failure='', job_started_at=?, updated_at=? WHERE id = ?`,
			in.Kind, in.JobID, in.Section, in.Instruction, now, now, reportID); err != nil {
			return false, err
		}
		r, err = threadReport(ctx, tx, id, reportID)
		out = r.AgentReport
		return err == nil, err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ReportJobResult is how a job ended: stopped, failed, or with a revision.
type ReportJobResult struct {
	JobID     string
	Cancelled bool
	Failure   string
	// Title replaces the report's title when a generation found one.
	Title    string
	Sections []model.ReportSection
	Basis    model.ReportBasis
	Usage    *model.Usage
	Run      *model.ChatRun
	Limit    int
	MaxBytes int
}

// SettleReportJob records how a job ended, once: a job that is no longer
// the report's pending one (stopped, superseded or deleted) changes
// nothing and returns false. A revision that does not fit fails the job.
func (s *Store) SettleReportJob(ctx context.Context, owner, id, reportID string, res ReportJobResult) (int, bool, error) {
	kind := "report.revised"
	switch {
	case res.Cancelled:
		kind = "report.stopped"
	case res.Failure != "":
		kind = "report.failed"
	}
	number := 0
	_, changed, err := s.changeThread(ctx, owner, id, kind, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		r, err := threadReport(ctx, tx, id, reportID)
		if err != nil {
			return false, err
		}
		if r.jobID != res.JobID || r.Job == nil || r.Job.State != "pending" {
			return false, nil
		}
		now := time.Now().UnixMilli()
		if res.Cancelled {
			_, err := tx.ExecContext(ctx, `UPDATE agent_report SET job='', job_id='', job_state='', job_section='',
				job_instruction='', job_failure='', job_started_at=0, updated_at=? WHERE id = ?`, now, reportID)
			return err == nil, err
		}
		failure := res.Failure
		if failure == "" && r.Revisions >= res.Limit {
			failure = "revisions_full"
		}
		if failure == "" {
			rev := model.ReportContent{
				ReportRevision: model.ReportRevision{Number: r.Revisions + 1, Kind: model.ReportGenerated, Usage: res.Usage, Run: res.Run},
				Sections:       res.Sections, Basis: res.Basis,
			}
			if r.Job.Kind == model.ReportJobRefine {
				rev.Kind, rev.Section = model.ReportRefined, r.Job.Section
			}
			err := insertRevision(ctx, tx, id, reportID, rev, res.MaxBytes)
			if errors.Is(err, ErrReportTooLong) {
				failure = "too_long"
			} else if err != nil {
				return false, err
			} else {
				number = rev.Number
				if res.Title != "" && r.Job.Kind == model.ReportJobGenerate {
					_, err = tx.ExecContext(ctx, `UPDATE agent_report SET title = ? WHERE id = ?`, res.Title, reportID)
				}
				return err == nil, err
			}
		}
		run, err := jsonOrNull(res.Run)
		if err != nil {
			return false, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE agent_report SET job_state='failed', job_id='', job_failure=?, job_run_json=?, updated_at=?
			WHERE id = ?`, failure, run, now, reportID)
		return err == nil, err
	})
	return number, changed, err
}

// ReportRevise is a person's change to a report: an edited section, or a
// restore that copies an older revision.
type ReportRevise struct {
	// Base is the revision the change starts from: it must still be the latest.
	Base    int
	Section string
	Body    string
	// Restore is the revision to copy; 0 for an edit.
	Restore  int
	Limit    int
	MaxBytes int
}

// ReviseReport saves a person's change as the report's next revision and
// returns its number. An edit that changes nothing saves nothing and
// returns the latest revision and false. A failed job's notice goes with
// the change.
func (s *Store) ReviseReport(ctx context.Context, owner, id, reportID string, in ReportRevise) (int, bool, error) {
	kind := "report.edited"
	if in.Restore > 0 {
		kind = "report.restored"
	}
	number := in.Base
	_, changed, err := s.changeThread(ctx, owner, id, kind, func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		if t.Archived {
			return false, ErrThreadConflict
		}
		r, err := threadReport(ctx, tx, id, reportID)
		if err != nil {
			return false, err
		}
		if r.Job != nil && r.Job.State == "pending" {
			return false, ErrReportBusy
		}
		if r.Revisions != in.Base || r.Revisions == 0 {
			return false, ErrReportStale
		}
		if r.Revisions >= in.Limit {
			return false, ErrRevisionsFull
		}
		from := in.Base
		if in.Restore > 0 {
			from = in.Restore
		}
		src, err := reportRevision(ctx, tx, reportID, from)
		if err != nil {
			return false, err
		}
		rev := model.ReportContent{
			ReportRevision: model.ReportRevision{Number: r.Revisions + 1, Kind: model.ReportEdited, Section: in.Section},
			Sections:       src.Sections, Basis: src.Basis,
		}
		if in.Restore > 0 {
			if in.Restore == in.Base {
				return false, nil
			}
			rev.Kind, rev.Section, rev.RestoredFrom = model.ReportRestored, "", in.Restore
		} else {
			found := false
			for i := range rev.Sections {
				if rev.Sections[i].Key != in.Section {
					continue
				}
				if rev.Sections[i].Body == in.Body {
					return false, nil
				}
				rev.Sections[i].Body, found = in.Body, true
			}
			if !found {
				rev.Sections = append(rev.Sections, model.ReportSection{Key: in.Section, Body: in.Body})
			}
		}
		if err := insertRevision(ctx, tx, id, reportID, rev, in.MaxBytes); err != nil {
			return false, err
		}
		number = rev.Number
		return true, nil
	})
	return number, changed, err
}

// DeleteReport erases one of the owner's reports with every revision,
// archived thread or not: taking data away is always allowed. No copy of
// its text is left in the database file or its write-ahead log.
func (s *Store) DeleteReport(ctx context.Context, owner, id, reportID string) error {
	_, _, err := s.writeThread(ctx, s.erase, owner, id, "report.deleted", func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, "DELETE FROM agent_report WHERE thread_id = ? AND id = ?", id, reportID)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			return false, ErrNotFound
		}
		return err == nil, err
	})
	return err
}

// PendingReportJob is a job a previous process left pending.
type PendingReportJob struct {
	Owner, ID, Report, JobID string
}

// PendingReportJobs is read once at boot, like PendingThreadTurns: a job
// whose answer is unknown fails as interrupted and is never replayed.
func (s *Store) PendingReportJobs(ctx context.Context) ([]PendingReportJob, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT coalesce(t.owner_user_id,?), t.id, r.id, r.job_id
		FROM agent_report r JOIN agent_thread t ON t.id = r.thread_id WHERE r.job_state = 'pending'`, model.ActorOperator)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingReportJob
	for rows.Next() {
		var p PendingReportJob
		if err := rows.Scan(&p.Owner, &p.ID, &p.Report, &p.JobID); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
