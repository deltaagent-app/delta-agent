package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Setting up agents for a project (migration 0115): one private row per
// person and project. Every write runs with secure_delete on and every
// deletion through erase, as for a private thread.

var (
	// ErrSetupBusy refuses a change while a proposal is being written.
	ErrSetupBusy = errors.New("agents are being proposed")
	// ErrSetupStale refuses a change to a proposal that is no longer the
	// current one.
	ErrSetupStale = errors.New("the proposal has changed")
	// ErrSetupMade refuses an edit of a proposed agent that was created.
	ErrSetupMade = errors.New("the agent is already created")
	// ErrSetupAgentGone answers for an agent that was created from a proposal
	// and deleted since. It is not created again.
	ErrSetupAgentGone = errors.New("the agent was created and deleted since")
)

const threadAgentSetupCols = `project_id, answers_json, scan, files_json, listed, revision, request, summary, agents_json, made_json,
	job_state, job_request, job_failure, coalesce(job_run_json, ''), updated_at, job_id, job_client`

// setupRow is a setup with what its writes check.
type setupRow struct {
	model.ThreadAgentSetup
	jobID, jobClient string
}

func (r *setupRow) pending() bool { return r.Job != nil && r.Job.State == "pending" }

func (r *setupRow) made(id string) bool {
	return slices.ContainsFunc(r.Made, func(m model.MadeAgent) bool { return m.ID == id })
}

func (r *setupRow) proposed(id string) int {
	return slices.IndexFunc(r.Agents, func(a model.ProposedAgent) bool { return a.ID == id })
}

func readThreadAgentSetup(ctx context.Context, q rowQuerier, owner, project string) (*setupRow, error) {
	var r setupRow
	var job model.ThreadAgentSetupJob
	var answers, files, agents, made, run string
	var updated int64
	err := q.QueryRowContext(ctx, `SELECT `+threadAgentSetupCols+` FROM thread_agent_setup
		WHERE owner_user_id IS ? AND project_id = ?`, threadUser(owner), project).
		Scan(&r.ProjectID, &answers, &r.Scan, &files, &r.Listed, &r.Revision, &r.Request, &r.Summary, &agents, &made,
			&job.State, &job.Request, &job.Failure, &run, &updated, &r.jobID, &r.jobClient)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	for _, f := range []struct {
		raw string
		out any
	}{{answers, &r.Answers}, {files, &r.Files}, {agents, &r.Agents}, {made, &r.Made}} {
		if err := json.Unmarshal([]byte(f.raw), f.out); err != nil {
			return nil, err
		}
	}
	if job.State != "" {
		if run != "" {
			if err := json.Unmarshal([]byte(run), &job.Run); err != nil {
				return nil, err
			}
		}
		r.Job = &job
	}
	at := fromMillis(updated)
	r.UpdatedAt = &at
	return &r, nil
}

// writeThreadAgentSetup stores every field of the row but its owner and project.
func writeThreadAgentSetup(ctx context.Context, tx *sql.Tx, owner string, r *setupRow) error {
	raw := make([]string, 4)
	for i, v := range []any{r.Answers, orEmpty(r.Files), orEmpty(r.Agents), orEmpty(r.Made)} {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		raw[i] = string(b)
	}
	var job model.ThreadAgentSetupJob
	var run any
	if r.Job != nil {
		job = *r.Job
		if job.Run != nil {
			b, err := json.Marshal(job.Run)
			if err != nil {
				return err
			}
			run = string(b)
		}
	}
	at := fromMillis(time.Now().UnixMilli())
	r.UpdatedAt = &at
	_, err := tx.ExecContext(ctx, `UPDATE thread_agent_setup SET answers_json = ?, scan = ?, files_json = ?, listed = ?, revision = ?,
		request = ?, summary = ?, agents_json = ?, made_json = ?, job_id = ?, job_client = ?, job_state = ?, job_request = ?,
		job_failure = ?, job_run_json = ?, updated_at = ? WHERE owner_user_id IS ? AND project_id = ?`,
		raw[0], r.Scan, raw[1], r.Listed, r.Revision, r.Request, r.Summary, raw[2], raw[3], r.jobID, r.jobClient,
		job.State, job.Request, job.Failure, run, toMillis(at), threadUser(owner), r.ProjectID)
	return err
}

func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// changeThreadAgentSetup runs change on the owner's row for a project and stores
// what it made of it. create adds the row when there is none; without it a
// missing row is ErrNotFound. change returns false to write nothing.
func (s *Store) changeThreadAgentSetup(ctx context.Context, owner, project string, create bool, change func(*sql.Tx, *setupRow) (bool, error)) (*model.ThreadAgentSetup, bool, error) {
	id, err := newID("tas")
	if err != nil {
		return nil, false, err
	}
	var r *setupRow
	var changed bool
	err = s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		if create {
			now := time.Now().UnixMilli()
			if _, err := tx.ExecContext(ctx, `INSERT INTO thread_agent_setup(id, owner_user_id, project_id, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, id, threadUser(owner), project, now, now); err != nil {
				return err
			}
		}
		var err error
		if r, err = readThreadAgentSetup(ctx, tx, owner, project); err != nil {
			return err
		}
		if changed, err = change(tx, r); err != nil || !changed {
			return err
		}
		return writeThreadAgentSetup(ctx, tx, owner, r)
	})
	if err != nil {
		return nil, false, err
	}
	return &r.ThreadAgentSetup, changed, nil
}

// ThreadAgentSetup reads the owner's setup of a project, or ErrNotFound.
func (s *Store) ThreadAgentSetup(ctx context.Context, owner, project string) (*model.ThreadAgentSetup, error) {
	r, err := readThreadAgentSetup(ctx, s.db, owner, project)
	if err != nil {
		return nil, err
	}
	return &r.ThreadAgentSetup, nil
}

// ThreadAgentSetupPatch changes what a person answered or one proposed agent; nil
// keeps a field.
type ThreadAgentSetupPatch struct {
	Answers *model.ThreadAgentSetupAnswers
	Scan    *bool
	// Agent replaces the proposed agent with its id, in proposal Revision.
	Agent    *model.ProposedAgent
	Revision int
}

// UpdateThreadAgentSetup saves answers and edits. It adds the row on the first.
func (s *Store) UpdateThreadAgentSetup(ctx context.Context, owner, project string, p ThreadAgentSetupPatch) (*model.ThreadAgentSetup, error) {
	out, _, err := s.changeThreadAgentSetup(ctx, owner, project, p.Agent == nil, func(_ *sql.Tx, r *setupRow) (bool, error) {
		if r.pending() {
			return false, ErrSetupBusy
		}
		if p.Answers != nil {
			r.Answers = *p.Answers
		}
		if p.Scan != nil {
			r.Scan = *p.Scan
		}
		if p.Agent != nil {
			i := r.proposed(p.Agent.ID)
			switch {
			case i < 0 || r.Revision != p.Revision:
				return false, ErrSetupStale
			case r.made(p.Agent.ID):
				return false, ErrSetupMade
			}
			r.Agents[i] = *p.Agent
		}
		return true, nil
	})
	return out, err
}

// ThreadAgentSetupStart opens a job. Revision is the proposal the person saw.
type ThreadAgentSetupStart struct {
	ClientID, JobID, Request string
	Revision                 int
}

// StartThreadAgentSetup marks a proposal as being written. started is false when
// the same ClientID started the last job already: that is a repeat.
func (s *Store) StartThreadAgentSetup(ctx context.Context, owner, project string, in ThreadAgentSetupStart) (setup *model.ThreadAgentSetup, started bool, err error) {
	return s.changeThreadAgentSetup(ctx, owner, project, true, func(_ *sql.Tx, r *setupRow) (bool, error) {
		switch {
		case r.jobClient == in.ClientID:
			return false, nil
		case r.pending():
			return false, ErrSetupBusy
		case r.Revision != in.Revision:
			return false, ErrSetupStale
		}
		r.jobID, r.jobClient = in.JobID, in.ClientID
		r.Job = &model.ThreadAgentSetupJob{State: "pending", Request: in.Request}
		return true, nil
	})
}

// ThreadAgentSetupRepeat reports whether clientID started the last job already.
func (s *Store) ThreadAgentSetupRepeat(ctx context.Context, owner, project, clientID string) (bool, error) {
	r, err := readThreadAgentSetup(ctx, s.db, owner, project)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil && r.jobClient == clientID, err
}

// ThreadAgentSetupResult is how a job ended: cancelled, failed, or a proposal.
type ThreadAgentSetupResult struct {
	JobID     string
	Cancelled bool
	Failure   string
	Run       *model.ChatRun
	// Read is true when the job read the repository: Files and Listed say
	// what it sent, however it ended.
	Read    bool
	Files   []model.ThreadAgentSetupFile
	Listed  int
	Summary string
	Agents  []model.ProposedAgent
}

// SettleThreadAgentSetup ends the job. A proposal replaces the one before it; any
// other end leaves that as it was. It changes nothing when another job, or
// none, is on the row.
func (s *Store) SettleThreadAgentSetup(ctx context.Context, owner, project string, res ThreadAgentSetupResult) (bool, error) {
	_, changed, err := s.changeThreadAgentSetup(ctx, owner, project, false, func(_ *sql.Tx, r *setupRow) (bool, error) {
		if !r.pending() || r.jobID != res.JobID {
			return false, nil
		}
		request := r.Job.Request
		r.jobID = ""
		if res.Read {
			r.Files, r.Listed = res.Files, res.Listed
		}
		switch {
		case res.Cancelled:
			r.Job = &model.ThreadAgentSetupJob{State: "cancelled", Request: request}
		case res.Failure != "":
			r.Job = &model.ThreadAgentSetupJob{State: "failed", Request: request, Failure: res.Failure, Run: res.Run}
		default:
			r.Job = nil
			if !res.Read {
				r.Files, r.Listed = nil, 0
			}
			r.Revision++
			r.Request, r.Summary, r.Agents = request, res.Summary, res.Agents
		}
		return true, nil
	})
	return changed, err
}

// ClearThreadAgentSetupJob takes a job that ended without a proposal off the row,
// or one that lost its worker.
func (s *Store) ClearThreadAgentSetupJob(ctx context.Context, owner, project string) (bool, error) {
	_, changed, err := s.changeThreadAgentSetup(ctx, owner, project, false, func(_ *sql.Tx, r *setupRow) (bool, error) {
		had := r.Job != nil
		r.Job, r.jobID = nil, ""
		return had, nil
	})
	return changed, err
}

// PendingThreadAgentSetup is a job a previous process left pending.
type PendingThreadAgentSetup struct{ Owner, Project, JobID string }

// PendingThreadAgentSetups is read once at boot, like PendingReportJobs.
func (s *Store) PendingThreadAgentSetups(ctx context.Context) ([]PendingThreadAgentSetup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT coalesce(owner_user_id, ?), project_id, job_id
		FROM thread_agent_setup WHERE job_state = 'pending'`, model.ActorOperator)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PendingThreadAgentSetup
	for rows.Next() {
		var p PendingThreadAgentSetup
		if err := rows.Scan(&p.Owner, &p.Project, &p.JobID); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CreateProposedAgent creates the agent of a proposal and records it in the
// same transaction, so however often and at whatever moment it is asked for,
// there is one. A repeat returns the agent there is and false. proposed is
// what the caller checked: when the row holds something else by now, it is
// ErrSetupStale.
func (s *Store) CreateProposedAgent(ctx context.Context, owner, project string, proposed model.ProposedAgent, a model.ThreadAgent, limit int) (*model.ThreadAgent, bool, error) {
	a.ID = proposed.ID
	var out *model.ThreadAgent
	_, created, err := s.changeThreadAgentSetup(ctx, owner, project, false, func(tx *sql.Tx, r *setupRow) (bool, error) {
		var err error
		if r.made(a.ID) {
			if out, err = ownedThreadAgent(ctx, tx, owner, a.ID); errors.Is(err, ErrNotFound) {
				err = ErrSetupAgentGone
			}
			return false, err
		}
		if r.pending() {
			return false, ErrSetupBusy
		}
		if i := r.proposed(a.ID); i < 0 || !reflect.DeepEqual(r.Agents[i], proposed) {
			return false, ErrSetupStale
		}
		if out, err = insertThreadAgent(ctx, tx, owner, a, limit); err != nil {
			return false, err
		}
		r.Made = append(r.Made, model.MadeAgent{ID: a.ID, Name: out.Name})
		return true, nil
	})
	if err != nil {
		return nil, false, err
	}
	return out, created, nil
}

// DeleteThreadAgentSetup erases the owner's row: answers, proposal and requests.
// The agents created from it stay.
func (s *Store) DeleteThreadAgentSetup(ctx context.Context, owner, project string) error {
	return s.erase(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM thread_agent_setup WHERE owner_user_id IS ? AND project_id = ?`, threadUser(owner), project)
		return err
	})
}
