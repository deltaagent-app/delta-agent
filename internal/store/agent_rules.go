package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The changes to what agents may do without asking that an agent proposed and
// a person accepted: of an agent itself, of a project's permissions and of its
// dialog rules. Each compares with what the person saw, writes and marks the
// action done in one transaction, as MakeProtectedBranchesChange does: one
// still running after a crash has changed nothing.

// ErrChangedMeanwhile refuses to write over a value that is no longer the one
// the change was made for.
var ErrChangedMeanwhile = errors.New("this was changed meanwhile")

// makeAccepted carries out a running action of the owner's thread that a person
// accepted: write runs in the transaction that marks it done. ErrActionState
// when it is not running or nobody accepted it.
func (s *Store) makeAccepted(ctx context.Context, owner, thread, id string, write func(tx *sql.Tx, now time.Time) error) error {
	_, made, err := s.changeThread(ctx, owner, thread, "action."+model.ActionDone, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		now := time.Now().UTC()
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = 'done', error = '', updated_at = ?
			WHERE thread_id = ? AND id = ? AND state = 'running' AND decided_at IS NOT NULL`, toMillis(now), thread, id)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return false, err
		}
		if err := write(tx, now); err != nil {
			return false, err
		}
		return true, nil
	})
	if err == nil && !made {
		err = ErrActionState
	}
	return err
}

// AgentRules is how far an agent goes for its owner without asking.
type AgentRules struct {
	Autonomy     model.Autonomy
	Limits       model.AgentLimits
	CloseTasks   bool
	CloseIssues  bool
	PushBranches bool
	PullBranches bool
	Paused       bool
}

// AgentRulesChange replaces those of one of the owner's agents, "" for the
// built-in one.
type AgentRulesChange struct {
	Agent string
	// From is what it was proposed for, and To the new ones.
	From, To AgentRules
}

func agentRules(ctx context.Context, q rowQuerier, owner, agent string) (AgentRules, error) {
	if agent == "" {
		b, err := builtinAgent(ctx, q, owner)
		return AgentRules{b.Autonomy, b.Limits, b.CloseTasks, b.CloseIssues, b.PushBranches, b.PullBranches, b.Paused}, err
	}
	a, err := ownedThreadAgent(ctx, q, owner, agent)
	if err != nil {
		return AgentRules{}, err
	}
	return AgentRules{a.Autonomy, a.Limits, a.CloseTasks, a.CloseIssues, a.PushBranches, a.PullBranches, a.Paused}, nil
}

// MakeAgentRulesChange carries out an accepted change of an agent the owner of
// the thread owns. ErrNotFound when it is not theirs, ErrChangedMeanwhile when
// its rules are no longer From.
func (s *Store) MakeAgentRulesChange(ctx context.Context, owner, thread, id string, c AgentRulesChange) error {
	return s.makeAccepted(ctx, owner, thread, id, func(tx *sql.Tx, now time.Time) error {
		is, err := agentRules(ctx, tx, owner, c.Agent)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(is, c.From) {
			return ErrChangedMeanwhile
		}
		to := c.To
		if c.Agent == "" {
			_, err = updateBuiltinAgent(ctx, tx, owner, BuiltinAgentPatch{Autonomy: &to.Autonomy, Limits: &to.Limits,
				CloseTasks: &to.CloseTasks, CloseIssues: &to.CloseIssues, PushBranches: &to.PushBranches, PullBranches: &to.PullBranches})
		} else if _, err = tx.ExecContext(ctx, `UPDATE thread_agent SET autonomy = ?, close_tasks = ?, close_issues = ?, push_branches = ?, pull_branches = ?, updated_at = ?
			WHERE id = ? AND owner_user_id IS ?`, to.Autonomy, to.CloseTasks, to.CloseIssues, to.PushBranches, to.PullBranches, toMillis(now), c.Agent, threadUser(owner)); err == nil {
			err = setAgentLimits(ctx, tx, owner, c.Agent, to.Limits)
		}
		if err != nil || to.Paused == is.Paused {
			return err
		}
		return pauseAgent(ctx, tx, owner, c.Agent, to.Paused)
	})
}

// ProjectPermissions are the settings of a project that let agents act without
// a card.
type ProjectPermissions struct {
	Mode, UnattendedMode string
	CloseMergedTasks     bool
}

// ProjectPermissionsChange replaces those of a project.
type ProjectPermissionsChange struct {
	Project  string
	From, To ProjectPermissions
}

// MakeProjectPermissionsChange carries out an accepted change of a project's
// permissions. Switching on that merged tasks are marked done counts for merges
// from then on. ErrChangedMeanwhile when they are no longer From.
func (s *Store) MakeProjectPermissionsChange(ctx context.Context, owner, thread, id string, c ProjectPermissionsChange) error {
	return s.makeAccepted(ctx, owner, thread, id, func(tx *sql.Tx, now time.Time) error {
		var is ProjectPermissions
		err := tx.QueryRowContext(ctx, `SELECT permission_mode, unattended_permission_mode, close_merged_tasks FROM project WHERE id = ?`, c.Project).
			Scan(&is.Mode, &is.UnattendedMode, &is.CloseMergedTasks)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if is != c.From {
			return ErrChangedMeanwhile
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project SET permission_mode = ?, unattended_permission_mode = ?, updated_at = ? WHERE id = ?`,
			c.To.Mode, c.To.UnattendedMode, toMillis(now), c.Project); err != nil {
			return err
		}
		if c.To.CloseMergedTasks == is.CloseMergedTasks {
			return nil
		}
		var since int64
		if c.To.CloseMergedTasks {
			since = toMillis(now)
		}
		_, err = tx.ExecContext(ctx, `UPDATE project SET close_merged_tasks = ?, close_merged_since = ? WHERE id = ?`,
			c.To.CloseMergedTasks, since, c.Project)
		return err
	})
}

// DialogRuleChange adds, replaces or removes one dialog rule of a project.
type DialogRuleChange struct {
	Project string
	// From is the rule as it was proposed for, nil for a new one, and To what
	// it becomes, nil when it is removed. Of both only the kind, match, pattern
	// and whether it is on count.
	From, To *model.DialogRule
}

// ErrDialogRuleExists refuses a second rule that says the same.
var ErrDialogRuleExists = errors.New("the project has this rule already")

// SameDialogRule reports whether two rules answer the same in the same way.
func SameDialogRule(a, b model.DialogRule) bool {
	return a.Kind == b.Kind && a.Match == b.Match && a.Pattern == b.Pattern && a.Enabled == b.Enabled
}

// MakeDialogRuleChange carries out an accepted change of a dialog rule.
// ErrNotFound when the rule is gone, ErrChangedMeanwhile when it is no longer
// From, ErrDialogRuleExists when another one has To's pattern by now.
func (s *Store) MakeDialogRuleChange(ctx context.Context, owner, thread, id string, c DialogRuleChange) error {
	return s.makeAccepted(ctx, owner, thread, id, func(tx *sql.Tx, now time.Time) error {
		rules, err := queryDialogRules(ctx, tx, `SELECT `+dialogRuleColumns+` FROM dialog_rule WHERE project_id = ? ORDER BY created_at ASC, rowid ASC`, c.Project)
		if err != nil {
			return err
		}
		found := false
		for _, r := range rules {
			if c.From != nil && r.ID == c.From.ID {
				if !SameDialogRule(r, *c.From) {
					return ErrChangedMeanwhile
				}
				found = true
			} else if c.To != nil && r.Kind == c.To.Kind && r.Match == c.To.Match && r.Pattern == c.To.Pattern {
				return ErrDialogRuleExists
			}
		}
		switch {
		case c.From != nil && !found:
			return ErrNotFound
		case c.From == nil:
			rule, err := newID("drl")
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO dialog_rule (id, project_id, kind, match, pattern, note, enabled, uses, created_at, updated_at)
				SELECT ?1, id, ?3, ?4, ?5, '', ?6, 0, ?7, ?7 FROM project WHERE id = ?2`,
				rule, c.Project, c.To.Kind, c.To.Match, c.To.Pattern, boolInt(c.To.Enabled), toMillis(now))
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n > 0 {
				return err
			}
			return ErrNotFound
		case c.To == nil:
			_, err = tx.ExecContext(ctx, `DELETE FROM dialog_rule WHERE id = ?`, c.From.ID)
		default:
			_, err = tx.ExecContext(ctx, `UPDATE dialog_rule SET kind = ?, match = ?, pattern = ?, enabled = ?, updated_at = ? WHERE id = ?`,
				c.To.Kind, c.To.Match, c.To.Pattern, boolInt(c.To.Enabled), toMillis(now), c.From.ID)
		}
		return err
	})
}
