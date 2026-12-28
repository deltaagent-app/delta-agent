package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Plans of Agent mode (migration 0119). The table is private: written with
// secure_delete on and erased with the thread.

var (
	// ErrPlanOpen refuses a second plan beside one that is not approved yet.
	ErrPlanOpen = errors.New("this conversation has a plan that is not approved yet")
	// ErrPlanStale refuses a change made from an older revision.
	ErrPlanStale = errors.New("the plan has changed since")
	// ErrPlanState refuses a step the plan's state does not allow.
	ErrPlanState = errors.New("the plan is not in that state")
)

const agentPlanCols = `p.id, p.turn, p.state, p.revision, p.edited, p.untrusted, p.task_output, p.project_id, p.new_project_json,
	p.body_json, p.error, p.starts, p.starts_level, p.hold_json, p.created_at, p.updated_at`

// planBody is what body_json holds.
type planBody struct {
	Parent model.PlanIssue  `json:"parent"`
	Items  []model.PlanItem `json:"items"`
}

func scanAgentPlan(row rowScanner, more ...any) (*model.AgentPlan, error) {
	var p model.AgentPlan
	var project, body, hold string
	var created, updated int64
	err := row.Scan(append([]any{&p.ID, &p.Turn, &p.State, &p.Revision, &p.Edited, &p.Untrusted, &p.TaskOutput, &p.ProjectID, &project,
		&body, &p.Error, &p.Starts, &p.StartsLevel, &hold, &created, &updated}, more...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var b planBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return nil, err
	}
	p.Parent, p.Items = b.Parent, orEmpty(b.Items)
	if project != "" {
		if err := json.Unmarshal([]byte(project), &p.NewProject); err != nil {
			return nil, err
		}
	}
	if hold != "" {
		if err := json.Unmarshal([]byte(hold), &p.Hold); err != nil {
			return nil, err
		}
	}
	p.CreatedAt, p.UpdatedAt = fromMillis(created), fromMillis(updated)
	return &p, nil
}

func agentPlanByID(ctx context.Context, q rowQuerier, thread, id string) (*model.AgentPlan, error) {
	return scanAgentPlan(q.QueryRowContext(ctx, `SELECT `+agentPlanCols+` FROM agent_plan p WHERE p.thread_id = ? AND p.id = ?`, thread, id))
}

// planTexts are the JSON columns of p. What a view adds to it is left out.
func planTexts(p *model.AgentPlan) (project, body, hold string, err error) {
	text := func(v any) string {
		b, e := json.Marshal(v)
		err = errors.Join(err, e)
		return string(b)
	}
	b := planBody{Parent: p.Parent, Items: slices.Clone(orEmpty(p.Items))}
	b.Parent.Issue = nil
	for i := range b.Items {
		b.Items[i].Issue, b.Items[i].Start = nil, nil
	}
	if p.NewProject != nil {
		project = text(p.NewProject)
	}
	if p.Hold != nil {
		hold = text(p.Hold)
	}
	return project, text(b), hold, err
}

func writeAgentPlan(ctx context.Context, tx *sql.Tx, p *model.AgentPlan) error {
	project, body, hold, err := planTexts(p)
	if err != nil {
		return err
	}
	p.UpdatedAt = fromMillis(time.Now().UnixMilli())
	_, err = tx.ExecContext(ctx, `UPDATE agent_plan SET turn = ?, state = ?, revision = ?, edited = ?, untrusted = ?, task_output = ?,
		project_id = ?, new_project_json = ?, body_json = ?, error = ?, starts = ?, starts_level = ?, hold_json = ?, updated_at = ? WHERE id = ?`,
		p.Turn, p.State, p.Revision, p.Edited, p.Untrusted, p.TaskOutput,
		p.ProjectID, project, body, p.Error, p.Starts, p.StartsLevel, hold, toMillis(p.UpdatedAt), p.ID)
	return err
}

// changeAgentPlan runs change on a plan of the owner's thread and stores what
// it made of it, unless that returns false.
func (s *Store) changeAgentPlan(ctx context.Context, owner, thread, id, kind string, change func(*sql.Tx, *model.AgentPlan) (bool, error)) (*model.AgentPlan, bool, error) {
	var p *model.AgentPlan
	_, changed, err := s.changeThread(ctx, owner, thread, "plan."+kind, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		var err error
		if p, err = agentPlanByID(ctx, tx, thread, id); err != nil {
			return false, err
		}
		ok, err := change(tx, p)
		if err != nil || !ok {
			return false, err
		}
		return true, writeAgentPlan(ctx, tx, p)
	})
	if err != nil {
		return nil, false, err
	}
	return p, changed, nil
}

func pendingTurn(ctx context.Context, tx *sql.Tx, thread string, turn int64) error {
	var pending bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_message WHERE thread_id = ? AND seq = ? AND state = 'pending')`,
		thread, turn).Scan(&pending)
	if err == nil && !pending {
		err = ErrThreadConflict
	}
	return err
}

// DraftPlan stores a plan the owner's pending turn p.Turn drafts under key.
// added is false when the thread holds one with that key already, which it
// then returns. ErrPlanOpen when another one is not approved yet.
func (s *Store) DraftPlan(ctx context.Context, owner, thread, key string, p model.AgentPlan) (out *model.AgentPlan, added bool, err error) {
	id, err := newID("pln")
	if err != nil {
		return nil, false, err
	}
	project, body, _, err := planTexts(&p)
	if err != nil {
		return nil, false, err
	}
	_, added, err = s.changeThread(ctx, owner, thread, "plan.drafted", func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		if err := pendingTurn(ctx, tx, thread, p.Turn); err != nil {
			return false, err
		}
		var err error
		out, err = scanAgentPlan(tx.QueryRowContext(ctx, `SELECT `+agentPlanCols+` FROM agent_plan p
			WHERE p.thread_id = ? AND (p.draft_key = ? OR p.state <> 'created') ORDER BY p.draft_key = ? DESC, p.rowid DESC LIMIT 1`, thread, key, key))
		if err == nil {
			var held string
			if err := tx.QueryRowContext(ctx, `SELECT draft_key FROM agent_plan WHERE id = ?`, out.ID).Scan(&held); err != nil {
				return false, err
			}
			if held != key {
				return false, ErrPlanOpen
			}
			return false, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return false, err
		}
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_plan(id, thread_id, turn, draft_key, untrusted, task_output, project_id, new_project_json, body_json, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, thread, p.Turn, key, p.Untrusted, p.TaskOutput, p.ProjectID, project, body, now, now); err != nil {
			return false, err
		}
		out, err = agentPlanByID(ctx, tx, thread, id)
		return err == nil, err
	})
	if err != nil {
		return nil, false, err
	}
	return out, added, nil
}

// RevisePlan replaces what a draft says with what next says, which was made
// from next.Revision. The pending turn next.Turn does it, or the person when
// byPerson is set: the outline then stays where it is. The same revision made
// twice is one: a repeat finds what it wanted and changes nothing.
func (s *Store) RevisePlan(ctx context.Context, owner, thread string, next model.AgentPlan, byPerson bool) (*model.AgentPlan, bool, error) {
	wantProject, wantBody, _, err := planTexts(&next)
	if err != nil {
		return nil, false, err
	}
	return s.changeAgentPlan(ctx, owner, thread, next.ID, "revised", func(tx *sql.Tx, p *model.AgentPlan) (bool, error) {
		if p.State != model.PlanDraft {
			return false, ErrPlanState
		}
		project, body, _, err := planTexts(p)
		if err != nil {
			return false, err
		}
		if project == wantProject && body == wantBody && p.ProjectID == next.ProjectID && byPerson {
			return false, nil
		}
		if p.Revision != next.Revision {
			return false, ErrPlanStale
		}
		if !byPerson {
			if err := pendingTurn(ctx, tx, thread, next.Turn); err != nil {
				return false, err
			}
			p.Turn = next.Turn
			p.Untrusted, p.TaskOutput = p.Untrusted || next.Untrusted, p.TaskOutput || next.TaskOutput
		}
		p.Edited = byPerson
		p.Revision++
		p.ProjectID, p.NewProject, p.Parent, p.Items, p.Error = next.ProjectID, next.NewProject, next.Parent, next.Items, ""
		return true, nil
	})
}

// PlanStart is what the person chose about starting the work of a plan.
type PlanStart struct {
	On    bool
	Level model.Autonomy
}

func (c PlanStart) set(p *model.AgentPlan) {
	p.Starts, p.StartsLevel = "", ""
	if c.On {
		p.Starts, p.StartsLevel = model.PlanStartsOn, c.Level
	}
}

// BeginPlanProject takes a draft to creating: the caller now makes its
// project. Only one caller gets there; the others are told false, with the
// plan as it is.
func (s *Store) BeginPlanProject(ctx context.Context, owner, thread, id string, revision int, start PlanStart) (*model.AgentPlan, bool, error) {
	return s.changeAgentPlan(ctx, owner, thread, id, "creating", func(_ *sql.Tx, p *model.AgentPlan) (bool, error) {
		switch {
		case p.Revision != revision:
			return false, ErrPlanStale
		case p.State != model.PlanDraft:
			return false, nil
		}
		p.State, p.Error = model.PlanCreating, ""
		start.set(p)
		return true, nil
	})
}

// FailPlan takes a plan that was being created back to a draft and says why.
// project is the one that was made for it all the same, "" for none.
func (s *Store) FailPlan(ctx context.Context, owner, thread, id, project, reason string) (*model.AgentPlan, bool, error) {
	return s.changeAgentPlan(ctx, owner, thread, id, "failed", func(_ *sql.Tx, p *model.AgentPlan) (bool, error) {
		if p.State != model.PlanCreating {
			return false, nil
		}
		p.State, p.Error, p.Starts, p.StartsLevel = model.PlanDraft, reason, "", ""
		if project != "" {
			p.ProjectID, p.NewProject = project, nil
		}
		return true, nil
	})
}

// PlanFiling is the issues of an approved plan.
type PlanFiling struct {
	Owner, ThreadID, PlanID string
	Revision                int
	// From is the state it is filed from: draft, or creating when its
	// project was just made.
	From      string
	ProjectID string
	Parent    model.Issue
	// Items are the sub-issues by item id. Their parent and blockers are
	// filled in here.
	Items map[string]model.Issue
	Start PlanStart
}

// FilePlan creates the issues of a plan and takes it to created, all in one
// transaction, so either every issue exists or none does. The issues are made
// after the ones they wait for and ranked as the outline has them. filed are
// the ids of the new ones, the parent first; none when the plan was created
// before.
func (s *Store) FilePlan(ctx context.Context, f PlanFiling, defaultPrefix string) (plan *model.AgentPlan, filed []string, err error) {
	if err := prepareIssue(&f.Parent); err != nil {
		return nil, nil, err
	}
	items := make(map[string]*model.Issue, len(f.Items))
	for id, iss := range f.Items {
		iss.ParentID = f.Parent.ID
		if err := prepareIssue(&iss); err != nil {
			return nil, nil, err
		}
		items[id] = &iss
	}
	plan, _, err = s.changeAgentPlan(ctx, f.Owner, f.ThreadID, f.PlanID, "created", func(tx *sql.Tx, p *model.AgentPlan) (bool, error) {
		filed = nil
		switch {
		case p.State == model.PlanCreated:
			return false, nil
		case p.State != f.From || p.Revision != f.Revision:
			return false, ErrPlanStale
		}
		order, circle := model.PlanOrder(p.Items)
		if circle != nil {
			return false, errors.New("store: file plan: its items wait for each other")
		}
		if err := insertIssue(ctx, tx, &f.Parent, defaultPrefix); err != nil {
			return false, err
		}
		filed = append(filed, f.Parent.ID)
		for _, n := range order {
			iss := items[p.Items[n].ID]
			if iss == nil {
				return false, errors.New("store: file plan: an item has no issue")
			}
			iss.BlockedBy = nil
			for _, id := range p.Items[n].BlockedBy {
				if b := items[id]; b != nil {
					iss.BlockedBy = append(iss.BlockedBy, b.ID)
				}
			}
			if err := insertIssue(ctx, tx, iss, defaultPrefix); err != nil {
				return false, err
			}
			filed = append(filed, iss.ID)
		}
		// Each insert ranked its issue first.
		first := f.Parent.SortOrder - float64(len(p.Items))
		rank := func(id string, at int) error {
			_, err := tx.ExecContext(ctx, `UPDATE issue SET sort_order = ? WHERE id = ?`, first+float64(at), id)
			return err
		}
		if err := rank(f.Parent.ID, 0); err != nil {
			return false, err
		}
		p.Parent.IssueID = f.Parent.ID
		for i := range p.Items {
			p.Items[i].IssueID = items[p.Items[i].ID].ID
			if err := rank(p.Items[i].IssueID, i+1); err != nil {
				return false, err
			}
		}
		if p.State == model.PlanDraft {
			f.Start.set(p)
		}
		p.State, p.Error, p.ProjectID, p.NewProject = model.PlanCreated, "", f.ProjectID, nil
		return true, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return plan, filed, nil
}

// SetPlanStarts lets the work of a created plan start, or stops further
// starts. Either forgets what kept its items.
func (s *Store) SetPlanStarts(ctx context.Context, owner, thread, id string, start PlanStart) (*model.AgentPlan, bool, error) {
	return s.changeAgentPlan(ctx, owner, thread, id, "starts", func(_ *sql.Tx, p *model.AgentPlan) (bool, error) {
		switch {
		case p.State != model.PlanCreated:
			return false, ErrPlanState
		case !start.On && p.Starts != model.PlanStartsOn:
			return false, nil
		}
		start.set(p)
		if !start.On {
			p.Starts = model.PlanStartsStopped
		}
		p.Hold = nil
		for i := range p.Items {
			p.Items[i].Wait = nil
		}
		return true, nil
	})
}

// SetPlanWaits records what a plan whose work starts by itself waits for, by
// item id. It is no change of the thread: that keeps its place in the list.
func (s *Store) SetPlanWaits(ctx context.Context, thread, id string, hold *model.PlanWait, waits map[string]*model.PlanWait) (bool, error) {
	changed := false
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		p, err := agentPlanByID(ctx, tx, thread, id)
		if errors.Is(err, ErrNotFound) || err == nil && p.Starts != model.PlanStartsOn {
			return nil
		}
		if err != nil {
			return err
		}
		_, before, held, err := planTexts(p)
		if err != nil {
			return err
		}
		p.Hold = hold
		for i := range p.Items {
			p.Items[i].Wait = waits[p.Items[i].ID]
		}
		_, after, holds, err := planTexts(p)
		if err != nil || before == after && held == holds {
			return err
		}
		changed = true
		return writeAgentPlan(ctx, tx, p)
	})
	return changed && err == nil, err
}

// EndPlanStarts records that a plan has nothing left to start.
func (s *Store) EndPlanStarts(ctx context.Context, thread, id string) (bool, error) {
	n := int64(0)
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE agent_plan SET starts = 'done', hold_json = '', updated_at = ? WHERE thread_id = ? AND id = ? AND starts = 'on'`,
			time.Now().UnixMilli(), thread, id)
		if err == nil {
			n, err = res.RowsAffected()
		}
		return err
	})
	return n > 0 && err == nil, err
}

// BeginPlanStart records the start of one item of a plan as an action of its
// thread, running, to be carried out by the caller. a.ID follows from the item,
// so an item has one such action: begun is false when it is there already,
// unless it failed, and when the person stopped further starts or paused the
// agent meanwhile.
func (s *Store) BeginPlanStart(ctx context.Context, owner, thread, plan string, a model.AgentAction) (out model.AgentAction, begun bool, err error) {
	_, begun, err = s.changeThread(ctx, owner, thread, "action."+model.ActionRunning, func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		if paused, err := agentPaused(ctx, tx, owner, t.AgentID); paused || err != nil {
			return false, err
		}
		p, err := agentPlanByID(ctx, tx, thread, plan)
		if errors.Is(err, ErrNotFound) || err == nil && (p.State != model.PlanCreated || p.Starts != model.PlanStartsOn) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		now := time.Now().UnixMilli()
		found, err := agentActionByID(ctx, tx, thread, a.ID)
		switch {
		case err == nil && found.State != model.ActionFailed:
			out = found
			return false, nil
		case err == nil:
			_, err = tx.ExecContext(ctx, `UPDATE agent_action SET state = 'running', input_json = ?, error = '', decided_at = NULL, updated_at = ? WHERE id = ?`, string(a.Input), now, a.ID)
		case errors.Is(err, ErrNotFound):
			_, err = tx.ExecContext(ctx, `INSERT INTO agent_action
				(id, thread_id, turn, idempotency_key, name, title, input_json, project_id, target_id, task_id, approval, state, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 'running', ?, ?)`,
				a.ID, thread, p.Turn, "plan:"+a.ID, a.Name, a.Title, string(a.Input), a.ProjectID, a.TargetID, a.TaskID, now, now)
		}
		if err != nil {
			return false, err
		}
		out, err = agentActionByID(ctx, tx, thread, a.ID)
		return err == nil, err
	})
	return out, begun, err
}

// DeletePlanDraft erases a plan that was not approved.
func (s *Store) DeletePlanDraft(ctx context.Context, owner, thread, id string) error {
	_, _, err := s.writeThread(ctx, s.erase, owner, thread, "plan.deleted", func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		p, err := agentPlanByID(ctx, tx, thread, id)
		if err != nil {
			return false, err
		}
		if p.State != model.PlanDraft {
			return false, ErrPlanState
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM agent_plan WHERE id = ?`, id)
		return err == nil, err
	})
	return err
}

// GetAgentPlan reads one plan of the owner's thread.
func (s *Store) GetAgentPlan(ctx context.Context, owner, thread, id string) (*model.AgentPlan, error) {
	return scanAgentPlan(s.db.QueryRowContext(ctx, `SELECT `+agentPlanCols+` FROM agent_plan p
		JOIN agent_thread t ON t.id = p.thread_id WHERE t.owner_user_id IS ? AND t.id = ? AND p.id = ?`, threadUser(owner), thread, id))
}

// AgentPlans lists the plans of the owner's thread, oldest first.
func (s *Store) AgentPlans(ctx context.Context, owner, thread string) ([]*model.AgentPlan, error) {
	out, err := s.agentPlans(ctx, `t.owner_user_id IS ? AND t.id = ? ORDER BY p.created_at, p.rowid`, threadUser(owner), thread)
	plans := make([]*model.AgentPlan, len(out))
	for i := range out {
		plans[i] = out[i].Plan
	}
	return plans, err
}

// OwnedPlan is a plan with the thread it is of.
type OwnedPlan struct {
	Owner, Thread string
	Archived      bool
	Plan          *model.AgentPlan
}

// CreatingPlans are the ones a stopped server was making the project of. It is
// read once at boot.
func (s *Store) CreatingPlans(ctx context.Context) ([]OwnedPlan, error) {
	return s.agentPlans(ctx, `p.state = 'creating'`)
}

// StartingPlans are the created plans whose work starts by itself, oldest
// first.
func (s *Store) StartingPlans(ctx context.Context) ([]OwnedPlan, error) {
	return s.agentPlans(ctx, `p.starts = 'on' AND p.state = 'created' ORDER BY p.created_at, p.rowid`)
}

// ApprovedPlanStep reports whether an issue is one of the items of a plan that
// the owner approved in a thread with this agent ("" is the built-in one). The
// parent issue of a plan is not.
func (s *Store) ApprovedPlanStep(ctx context.Context, owner, agent, project, issue string) (bool, error) {
	var step bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_plan p JOIN agent_thread t ON t.id = p.thread_id,
		json_each(p.body_json, '$.items') i WHERE `+withAgent+` AND p.state = 'created' AND p.project_id = ?3 AND i.value ->> 'issue_id' = ?4)`,
		threadUser(owner), agent, project, issue).Scan(&step)
	return step, err
}

func (s *Store) agentPlans(ctx context.Context, where string, args ...any) ([]OwnedPlan, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentPlanCols+`, coalesce(t.owner_user_id, ?), t.id, t.archived FROM agent_plan p
		JOIN agent_thread t ON t.id = p.thread_id WHERE `+where, append([]any{model.ActorOperator}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OwnedPlan
	for rows.Next() {
		var o OwnedPlan
		if o.Plan, err = scanAgentPlan(rows, &o.Owner, &o.Thread, &o.Archived); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
