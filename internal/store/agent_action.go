package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"maps"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Actions of Agent mode (migrations 0103, 0113, 0117 and 0132). Their tables are
// private: written with secure_delete on and erased with the thread.

// ErrActionState refuses a step an action's state no longer allows.
var ErrActionState = errors.New("the action is not in that state")

const agentActionCols = "c.id, c.turn, c.name, c.title, c.input_json, c.project_id, c.approval, c.state, c.error, c.target_id, c.task_id, c.at_limit, c.event_id, c.undone_at, c.decided_at, c.decided_by, c.decided_name, c.created_at, c.updated_at"

func scanAgentAction(row rowScanner, more ...any) (model.AgentAction, error) {
	var a model.AgentAction
	var input string
	var created, updated int64
	var event, undone, decided sql.NullInt64
	err := row.Scan(append([]any{&a.ID, &a.Turn, &a.Name, &a.Title, &input, &a.ProjectID, &a.Approval, &a.State, &a.Error, &a.TargetID, &a.TaskID,
		&a.Limit, &event, &undone, &decided, &a.DecidedByID, &a.DecidedBy, &created, &updated}, more...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	a.EventID = event.Int64
	if undone.Valid {
		at := fromMillis(undone.Int64)
		a.UndoneAt = &at
	}
	if decided.Valid {
		at := fromMillis(decided.Int64)
		a.DecidedAt = &at
	} else {
		a.DecidedByID, a.DecidedBy = "", ""
	}
	a.Input, a.CreatedAt, a.UpdatedAt = []byte(input), fromMillis(created), fromMillis(updated)
	return a, err
}

func agentActionByID(ctx context.Context, tx *sql.Tx, thread, id string) (model.AgentAction, error) {
	return scanAgentAction(tx.QueryRowContext(ctx, `SELECT `+agentActionCols+` FROM agent_action c WHERE c.thread_id = ? AND c.id = ?`, thread, id))
}

// NewAgentActionID is an id for AddAgentAction, for a caller that has to know
// it before the action is stored.
func NewAgentActionID() (string, error) { return newID("act") }

// AddAgentAction records what the owner's pending turn asks for under key:
// waiting when a.Approval names a reason, else running, to be carried out by
// the caller. added is false when the thread holds it already: made, open, or
// refused in this same turn. One that failed in this turn starts again, with
// the id and the task it had. a.ID is optional. ErrAgentPaused when the owner
// has paused the thread's agent: nothing is stored from that moment on. events
// are written with it, when it is added.
func (s *Store) AddAgentAction(ctx context.Context, owner, thread, key string, a model.AgentAction, events ...model.TimelineEvent) (out model.AgentAction, added bool, err error) {
	id := a.ID
	if id == "" {
		if id, err = NewAgentActionID(); err != nil {
			return out, false, err
		}
	}
	state := model.ActionRunning
	if a.Approval != "" {
		state = model.ActionWaiting
	}
	_, added, err = s.changeThread(ctx, owner, thread, "action."+state, func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_message WHERE thread_id = ? AND seq = ? AND state = 'pending')`,
			thread, a.Turn).Scan(&pending); err != nil {
			return false, err
		}
		if !pending {
			return false, ErrThreadConflict
		}
		if paused, err := agentPaused(ctx, tx, owner, t.AgentID); err != nil || paused {
			return false, cmp.Or(err, ErrAgentPaused)
		}
		now := time.Now().UnixMilli()
		found, err := scanAgentAction(tx.QueryRowContext(ctx, `SELECT `+agentActionCols+` FROM agent_action c
			WHERE c.thread_id = ? AND c.idempotency_key = ? AND (c.state IN ('waiting', 'running', 'done') OR c.turn = ?)
			ORDER BY c.state IN ('waiting', 'running', 'done') DESC, c.created_at DESC LIMIT 1`, thread, key, a.Turn))
		switch {
		case err == nil && found.State == model.ActionFailed:
			if _, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = ?, approval = ?, at_limit = ?, error = '', decided_at = NULL, updated_at = ? WHERE id = ?`,
				state, a.Approval, a.Limit, now, found.ID); err != nil {
				return false, err
			}
			id = found.ID
		case err == nil:
			out = found
			return false, nil
		case !errors.Is(err, ErrNotFound):
			return false, err
		default:
			if _, err := tx.ExecContext(ctx, `INSERT INTO agent_action
				(id, thread_id, turn, idempotency_key, name, title, input_json, project_id, target_id, task_id, approval, at_limit, state, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, thread, a.Turn, key, a.Name, a.Title, string(a.Input), a.ProjectID, a.TargetID, a.TaskID, a.Approval, a.Limit, state, now, now); err != nil {
				return false, err
			}
		}
		if err := insertEvents(ctx, tx, events); err != nil {
			return false, err
		}
		out, err = agentActionByID(ctx, tx, thread, id)
		return err == nil, err
	})
	return out, added, err
}

// HeldAgentAction finds the change the owner's thread holds under key, open
// or made. ErrNotFound when there is none.
func (s *Store) HeldAgentAction(ctx context.Context, owner, thread, key string) (model.AgentAction, error) {
	return scanAgentAction(s.db.QueryRowContext(ctx, `SELECT `+agentActionCols+` FROM agent_action c
		JOIN agent_thread t ON t.id = c.thread_id WHERE t.owner_user_id IS ? AND t.id = ? AND c.idempotency_key = ?
		AND c.state IN ('waiting', 'running', 'done')`, threadUser(owner), thread, key))
}

// IssueChange is what one action changes about issues that exist, written
// whole or not at all.
type IssueChange struct {
	// Issues are written as UpdateIssue writes them, with their blockers.
	Issues   []model.Issue
	Comments []model.IssueComment
	// Events go on the issues' timelines. Was is the place among them of the
	// one that holds what the change replaces: the action keeps its id, so
	// that it can be put back (UndoAgentAction).
	Events []model.TimelineEvent
	Was    int
	// CommentEvent is the payload of each comment's own event, which gets the
	// comment's id.
	CommentEvent map[string]any
}

// MakeIssueChange carries out a running action of the owner's thread by
// writing c, and marks it done in the same transaction: one still running
// after a crash has changed nothing. ErrActionState when it is not running.
func (s *Store) MakeIssueChange(ctx context.Context, owner, thread, id string, c IssueChange) error {
	_, made, err := s.changeThread(ctx, owner, thread, "action."+model.ActionDone, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		now := time.Now().UTC()
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = 'done', error = '', updated_at = ?
			WHERE thread_id = ? AND id = ? AND state = 'running'`, toMillis(now), thread, id)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return false, err
		}
		for _, iss := range c.Issues {
			if err := updateIssue(ctx, tx, iss); err != nil {
				return false, err
			}
			if err := replaceBlockers(ctx, tx, iss.ID, iss.BlockedBy, now); err != nil {
				return false, wrapID("set issue blockers", iss.ID, err)
			}
		}
		for i, e := range c.Events {
			if err := insertEvent(ctx, tx, e); err != nil {
				return false, err
			}
			if i != c.Was {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE agent_action SET event_id = last_insert_rowid() WHERE id = ?`, id); err != nil {
				return false, err
			}
		}
		for _, cm := range c.Comments {
			if err := insertIssueComment(ctx, tx, &cm); err != nil {
				return false, err
			}
			payload := maps.Clone(c.CommentEvent)
			if payload == nil {
				payload = map[string]any{}
			}
			payload["comment"] = cm.ID
			if err := insertEvent(ctx, tx, model.TimelineEvent{IssueID: cm.IssueID, Type: "issue.comment", Payload: payload, CreatedAt: cm.CreatedAt}); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	if err == nil && !made {
		err = ErrActionState
	}
	return err
}

// MoveAgentAction takes an action of the owner's thread from one state to
// another with what came of it; an empty target, or the action's own task,
// keeps the one it has. Only one caller gets it out of a state: the others
// are told ErrActionState, with the action as it is. One that waits again has
// no decision any more: what its owner accepted was the attempt before.
func (s *Store) MoveAgentAction(ctx context.Context, owner, thread, id, from, to, target, reason string, events ...model.TimelineEvent) (model.AgentAction, error) {
	var out model.AgentAction
	_, moved, err := s.changeThread(ctx, owner, thread, "action."+to, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = ?1, target_id = CASE WHEN ?2 IN ('', task_id) THEN target_id ELSE ?2 END, error = ?3, updated_at = ?4,
			decided_at = CASE WHEN ?1 = 'waiting' THEN NULL ELSE decided_at END
			WHERE thread_id = ?5 AND id = ?6 AND state = ?7`, to, target, reason, time.Now().UnixMilli(), thread, id, from)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, err
		}
		if n > 0 {
			if err := insertEvents(ctx, tx, events); err != nil {
				return false, err
			}
		}
		out, err = agentActionByID(ctx, tx, thread, id)
		return n > 0, err
	})
	if err == nil && !moved {
		err = ErrActionState
	}
	return out, err
}

// DecideAgentAction records the owner's answer to a waiting action of their
// thread: running when they accept it, or rejected. It keeps who answered (the
// actor on ctx, else the owner) and when. input replaces the one on the card
// with what they accept instead; nil keeps it. ErrActionState, with the action
// as it is, when it no longer waits. events are written with the answer.
func (s *Store) DecideAgentAction(ctx context.Context, owner, thread, id, to string, input []byte, events ...model.TimelineEvent) (model.AgentAction, error) {
	by, ok := model.ActorFrom(ctx)
	if !ok {
		by.ID = owner
	}
	var out model.AgentAction
	_, moved, err := s.changeThread(ctx, owner, thread, "action."+to, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = ?1, input_json = coalesce(?2, input_json), error = '',
			decided_at = ?3, decided_by = ?4, decided_name = ?5, updated_at = ?3
			WHERE thread_id = ?6 AND id = ?7 AND state = 'waiting'`, to, nullString(string(input)), time.Now().UnixMilli(), by.ID, by.Name, thread, id)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, err
		}
		if n > 0 {
			if err := insertEvents(ctx, tx, events); err != nil {
				return false, err
			}
		}
		out, err = agentActionByID(ctx, tx, thread, id)
		return n > 0, err
	})
	if err == nil && !moved {
		err = ErrActionState
	}
	return out, err
}

// RenewAgentAction puts a running action of the owner's thread back on its
// card with another input, for a card whose facts are no longer so.
func (s *Store) RenewAgentAction(ctx context.Context, owner, thread, id string, input []byte, reason string) (model.AgentAction, error) {
	return s.moveWithInput(ctx, owner, thread, id, model.ActionRunning, model.ActionWaiting, input, reason)
}

func (s *Store) moveWithInput(ctx context.Context, owner, thread, id, from, to string, input []byte, reason string) (model.AgentAction, error) {
	var out model.AgentAction
	_, moved, err := s.changeThread(ctx, owner, thread, "action."+to, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = ?1, input_json = ?2, error = ?3, updated_at = ?4,
			decided_at = CASE WHEN ?1 = 'waiting' THEN NULL ELSE decided_at END
			WHERE thread_id = ?5 AND id = ?6 AND state = ?7`, to, string(input), reason, time.Now().UnixMilli(), thread, id, from)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, err
		}
		out, err = agentActionByID(ctx, tx, thread, id)
		return n > 0, err
	})
	if err == nil && !moved {
		err = ErrActionState
	}
	return out, err
}

// SetAgentActionInput rewrites the input of a running action of the owner's
// thread, to keep on it what carrying it out came to. ErrActionState when it
// is not running.
func (s *Store) SetAgentActionInput(ctx context.Context, owner, thread, id string, input []byte) error {
	_, made, err := s.changeThread(ctx, owner, thread, "action."+model.ActionRunning, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET input_json = ?, updated_at = ?
			WHERE thread_id = ? AND id = ? AND state = 'running'`, string(input), time.Now().UnixMilli(), thread, id)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		return n > 0, err
	})
	if err == nil && !made {
		err = ErrActionState
	}
	return err
}

// GetAgentAction reads one action of the owner's thread.
func (s *Store) GetAgentAction(ctx context.Context, owner, thread, id string) (model.AgentAction, error) {
	return scanAgentAction(s.db.QueryRowContext(ctx, `SELECT `+agentActionCols+` FROM agent_action c
		JOIN agent_thread t ON t.id = c.thread_id WHERE t.owner_user_id IS ? AND t.id = ? AND c.id = ?`, threadUser(owner), thread, id))
}

// AgentActions lists the actions of the owner's thread, oldest first.
func (s *Store) AgentActions(ctx context.Context, owner, thread string) ([]model.AgentAction, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentActionCols+` FROM agent_action c
		JOIN agent_thread t ON t.id = c.thread_id WHERE t.owner_user_id IS ? AND t.id = ?
		ORDER BY c.turn, c.created_at, c.rowid`, threadUser(owner), thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.AgentAction
	for rows.Next() {
		a, err := scanAgentAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// RunningAgentAction is an action the server stopped in the middle of.
type RunningAgentAction struct {
	Owner, Thread string
	Action        model.AgentAction
}

// RunningAgentActions is read once at boot, before any turn starts.
func (s *Store) RunningAgentActions(ctx context.Context) ([]RunningAgentAction, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentActionCols+`, coalesce(t.owner_user_id, ?), t.id FROM agent_action c
		JOIN agent_thread t ON t.id = c.thread_id WHERE c.state = 'running'`, model.ActorOperator)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunningAgentAction
	for rows.Next() {
		var r RunningAgentAction
		if r.Action, err = scanAgentAction(rows, &r.Owner, &r.Thread); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FiledIssue is the ID of the issue filed under a submission key of the
// owner's thread, "" when none was.
func (s *Store) FiledIssue(ctx context.Context, owner, thread, key string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT p.issue_id FROM agent_proposal p JOIN agent_thread t ON t.id = p.thread_id
		WHERE t.owner_user_id IS ? AND t.id = ? AND p.proposal_key = ?`, threadUser(owner), thread, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// MarkTurnUntrusted records that a turn of the owner's thread rests on web
// pages or private files.
func (s *Store) MarkTurnUntrusted(ctx context.Context, owner, thread string, turn int64) error {
	return s.markTurn(ctx, "agent_untrusted_turn", owner, thread, turn)
}

// UntrustedTurns are the turns of the owner's thread MarkTurnUntrusted
// recorded.
func (s *Store) UntrustedTurns(ctx context.Context, owner, thread string) (map[int64]bool, error) {
	return s.markedTurns(ctx, "agent_untrusted_turn", owner, thread)
}

// markTurn puts a turn of the owner's thread in table, one of those that hold
// what turns rest on.
func (s *Store) markTurn(ctx context.Context, table, owner, thread string, turn int64) error {
	return s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		if _, err := ownedThread(ctx, tx, owner, thread); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO `+table+`(thread_id, turn) VALUES (?, ?)`, thread, turn)
		return err
	})
}

func (s *Store) markedTurns(ctx context.Context, table, owner, thread string) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.turn FROM `+table+` u JOIN agent_thread t ON t.id = u.thread_id
		WHERE t.owner_user_id IS ? AND t.id = ?`, threadUser(owner), thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var turn int64
		if err := rows.Scan(&turn); err != nil {
			return nil, err
		}
		out[turn] = true
	}
	return out, rows.Err()
}

// makesBakeOff is the action c that sets the contenders of the bake-off
// c.target_id to work: it names none of them in task_id. notMadeYet holds
// while it is carried out and they are not stored, when its input's runs are
// what counts.
const (
	makesBakeOff = `c.name = 'create_bake_off'`
	notMadeYet   = `NOT EXISTS (SELECT 1 FROM task k WHERE k.bake_off_id = c.target_id)`
)

// startsTask are the actions c that set a task to work, and withAgent the
// threads t of the owner ?1 with the agent ?2 ("" is the built-in one).
const (
	startsTask = `c.name IN ('start_issue', 'start_task', 'retry_task', 'ask_code', 'start_queued_task', 'follow_up_task', 'run_automation')`
	withAgent  = `t.owner_user_id IS ?1 AND t.agent_id IS nullif(?2, '') AND t.former_agent_id IS NULL`
)

// OpenAgentTasks counts the tasks an agent ("" is the built-in one) set to
// work for the owner, in all their threads with it, that are not finished: a
// task counts until it is done, failed or stopped, and once however often it
// was retried. except leaves one out, for a start that is about that task.
//
// A change that depends on it, or on AgentDay, has to hold a lock from here to
// AddAgentAction.
func (s *Store) OpenAgentTasks(ctx context.Context, owner, agent, except string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT c.task_id FROM agent_action c
		JOIN agent_thread t ON t.id = c.thread_id LEFT JOIN task k ON k.id = c.task_id
		WHERE `+withAgent+` AND `+startsTask+` AND c.task_id NOT IN ('', ?3)
		AND (c.state = 'running' OR c.state = 'done' AND k.status NOT IN ('done', 'failed', 'stopped'))
		UNION
		SELECT k.id FROM agent_action c JOIN agent_thread t ON t.id = c.thread_id JOIN task k ON k.bake_off_id = c.target_id
		WHERE `+withAgent+` AND `+makesBakeOff+` AND c.state IN ('running', 'done') AND k.id <> ?3
		AND k.status NOT IN ('done', 'failed', 'stopped')
		UNION
		SELECT c.id || ':' || j.key FROM agent_action c JOIN agent_thread t ON t.id = c.thread_id, json_each(c.input_json, '$.runs') j
		WHERE `+withAgent+` AND `+makesBakeOff+` AND c.state = 'running' AND `+notMadeYet+`)`,
		threadUser(owner), agent, except).Scan(&n)
	return n, err
}

// TaskStarter is the agent and the thread of the owner that started a task,
// nil when none of theirs did. Somebody else's agent has the name the owner
// last used it under.
func (s *Store) TaskStarter(ctx context.Context, owner, task string) (*model.TaskStarter, error) {
	var out model.TaskStarter
	err := s.db.QueryRowContext(ctx, `SELECT t.id, CASE WHEN a.owner_user_id IS t.owner_user_id THEN coalesce(a.name, t.agent_name) ELSE t.agent_name END
		FROM agent_action c JOIN agent_thread t ON t.id = c.thread_id LEFT JOIN thread_agent a ON a.id = t.agent_id
		WHERE t.owner_user_id IS ?1 AND c.state IN ('running', 'done') AND (
			c.task_id = ?2 AND c.task_id <> '' AND c.name IN ('start_issue', 'start_task', 'ask_code', 'follow_up_task', 'run_automation')
			OR `+makesBakeOff+` AND c.target_id = (SELECT bake_off_id FROM task WHERE id = ?2 AND bake_off_id <> ''))
		ORDER BY c.rowid LIMIT 1`, threadUser(owner), task).Scan(&out.ThreadID, &out.Agent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &out, err
}

// StartedByAgent reports whether an agent ("" is the built-in one) started a
// task for the owner, in a thread of theirs with it. Starting it again later
// (retry_task) does not count.
func (s *Store) StartedByAgent(ctx context.Context, owner, agent, task string) (bool, error) {
	var started bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_action c JOIN agent_thread t ON t.id = c.thread_id
		WHERE t.owner_user_id IS ?1 AND t.agent_id IS nullif(?2, '') AND t.former_agent_id IS NULL
		AND c.task_id = ?3 AND c.task_id <> '' AND c.name IN ('start_issue', 'start_task', 'follow_up_task') AND c.state = 'done')`,
		threadUser(owner), agent, task).Scan(&started)
	return started, err
}

// BuiltinAgent is what the owner set for the built-in Agent, with what holds
// when they set nothing.
func (s *Store) BuiltinAgent(ctx context.Context, owner string) (model.BuiltinAgent, error) {
	return builtinAgent(ctx, s.db, owner)
}

func builtinAgent(ctx context.Context, q rowQuerier, owner string) (model.BuiltinAgent, error) {
	b := model.BuiltinAgent{Autonomy: model.AutonomyManage}
	err := q.QueryRowContext(ctx, `SELECT autonomy, close_tasks, close_issues, push_branches, pull_branches, `+choiceCols+` FROM agent_builtin WHERE owner_user_id IS ?`,
		threadUser(owner)).Scan(append([]any{&b.Autonomy, &b.CloseTasks, &b.CloseIssues, &b.PushBranches, &b.PullBranches}, choiceFields(&b.Choice)...)...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return b, err
	}
	err = q.QueryRowContext(ctx, `SELECT `+agentLimitCols+` FROM agent_limit m WHERE m.owner_user_id IS ? AND m.agent_id IS NULL`,
		threadUser(owner)).Scan(agentLimitFields(&b.Limits, &b.Paused)...)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return b, err
}

// BuiltinAgentPatch changes what the owner set for the built-in Agent; nil
// keeps a field.
type BuiltinAgentPatch struct {
	Autonomy *model.Autonomy `json:"autonomy"`
	// Limits replaces all of the owner's own.
	Limits       *model.AgentLimits `json:"limits"`
	CloseTasks   *bool              `json:"close_tasks"`
	CloseIssues  *bool              `json:"close_issues"`
	PushBranches *bool              `json:"push_branches"`
	PullBranches *bool              `json:"pull_branches"`
	Choice       *model.ChatChoice  `json:"choice"`
}

// UpdateBuiltinAgent changes the owner's settings for the built-in Agent.
func (s *Store) UpdateBuiltinAgent(ctx context.Context, owner string, p BuiltinAgentPatch) (model.BuiltinAgent, error) {
	var out model.BuiltinAgent
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) (err error) {
		out, err = updateBuiltinAgent(ctx, tx, owner, p)
		return err
	})
	return out, err
}

func updateBuiltinAgent(ctx context.Context, tx *sql.Tx, owner string, p BuiltinAgentPatch) (model.BuiltinAgent, error) {
	out, err := builtinAgent(ctx, tx, owner)
	if err != nil {
		return out, err
	}
	if p.Autonomy != nil {
		out.Autonomy = *p.Autonomy
	}
	if p.Limits != nil {
		out.Limits = *p.Limits
		if err := setAgentLimits(ctx, tx, owner, "", out.Limits); err != nil {
			return out, err
		}
	}
	if p.CloseTasks != nil {
		out.CloseTasks = *p.CloseTasks
	}
	if p.CloseIssues != nil {
		out.CloseIssues = *p.CloseIssues
	}
	if p.PushBranches != nil {
		out.PushBranches = *p.PushBranches
	}
	if p.PullBranches != nil {
		out.PullBranches = *p.PullBranches
	}
	if p.Choice != nil {
		out.Choice = *p.Choice
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_builtin WHERE owner_user_id IS ?`, threadUser(owner)); err != nil {
		return out, err
	}
	c := out.Choice
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_builtin(owner_user_id, autonomy, close_tasks, close_issues, push_branches, pull_branches, `+choiceCols+`, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		threadUser(owner), out.Autonomy, out.CloseTasks, out.CloseIssues, out.PushBranches, out.PullBranches, c.Kind, c.Account, c.Model, c.Effort, time.Now().UnixMilli())
	return out, err
}

// StartingIssue reports whether an agent of anyone is starting the issue at
// this moment, so that its task may not be there yet.
func (s *Store) StartingIssue(ctx context.Context, issue string) (bool, error) {
	var starting bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_action
		WHERE target_id = ? AND name = 'start_issue' AND state = 'running')`, issue).Scan(&starting)
	return starting, err
}

// AgentTaskRefs are the tasks among ids that are in one of the projects, by
// id.
func (s *Store) AgentTaskRefs(ctx context.Context, projects, ids []string) (map[string]model.AgentTaskRef, error) {
	out := map[string]model.AgentTaskRef{}
	if len(projects) == 0 {
		return out, nil
	}
	for len(ids) > 0 {
		chunk := ids[:min(len(ids), readChunk)]
		ids = ids[len(chunk):]
		args := make([]any, 0, len(projects)+len(chunk))
		for _, list := range [][]string{projects, chunk} {
			for _, id := range list {
				args = append(args, id)
			}
		}
		rows, err := s.db.QueryContext(ctx, `SELECT id, title, status FROM task
			WHERE project_id IN (`+placeholders(len(projects))+`) AND id IN (`+placeholders(len(chunk))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var t model.AgentTaskRef
			if err := rows.Scan(&t.ID, &t.Title, &t.Status); err != nil {
				rows.Close()
				return nil, err
			}
			out[t.ID] = t
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// TaskWasTold reports whether an agent of Agent mode sent a task a message
// that ends with text since then.
func (s *Store) TaskWasTold(ctx context.Context, task, text string, since time.Time) (bool, error) {
	var told bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM message m JOIN run r ON r.id = m.run_id
		WHERE r.task_id = ?1 AND m.role = 'user' AND m.actor_name IS NOT NULL AND m.actor_id IS NULL
		AND substr(m.content, -length(?2)) = ?2 AND m.created_at >= ?3)`,
		task, text, since.UnixMilli()).Scan(&told)
	return told, err
}
