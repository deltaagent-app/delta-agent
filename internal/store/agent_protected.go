package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The steps of a sensitive agent action, as events without a task that stay when
// the private thread is deleted. The payload names the action, the project and
// the agent, and the actor is the person.
const (
	ActionProposedEvent = "agent_action.proposed"
	ActionAcceptedEvent = "agent_action.accepted"
	ActionRejectedEvent = "agent_action.rejected"
	// ActionFailedEvent: it was accepted and did not happen.
	ActionFailedEvent = "agent_action.failed"
)

// ErrProtectedBranchesChanged refuses to replace a list that is no longer the
// one the change was made for.
var ErrProtectedBranchesChanged = errors.New("the protected branches changed meanwhile")

// finishAccepted marks a running action done that a person has accepted. false
// when it is not running or nobody accepted it.
func finishAccepted(ctx context.Context, tx *sql.Tx, thread, id string, now int64) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = 'done', error = '', updated_at = ?
		WHERE thread_id = ? AND id = ? AND state = 'running' AND decided_at IS NOT NULL`, now, thread, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// AcceptedAction is a running action of the owner's thread that a person has
// accepted, for a write that carries it out.
type AcceptedAction struct{ Owner, Thread, ID string }

// writeAccepted runs write in one transaction. With an action it also marks
// that done there, so that one still running after a crash has changed
// nothing; ErrActionState, and nothing written, when it is not running or
// nobody accepted it.
func (s *Store) writeAccepted(ctx context.Context, by []AcceptedAction, write func(*sql.Tx) error) error {
	if len(by) == 0 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if err := write(tx); err != nil {
			return err
		}
		return tx.Commit()
	}
	a := by[0]
	_, made, err := s.changeThread(ctx, a.Owner, a.Thread, "action."+model.ActionDone, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		done, err := finishAccepted(ctx, tx, a.Thread, a.ID, toMillis(time.Now().UTC()))
		if err != nil || !done {
			return false, err
		}
		return true, write(tx)
	})
	if err == nil && !made {
		err = ErrActionState
	}
	return err
}

// ProtectedBranchesChange replaces the protected branches of a project.
type ProtectedBranchesChange struct {
	Project string
	// From is the list it was proposed for, and To the new one.
	From, To []string
}

// MakeProtectedBranchesChange carries out a running action of the owner's
// thread, which a person has accepted, by writing c. Comparing with From,
// writing and marking the action done are one transaction: one still
// running after a crash has changed nothing. ErrActionState when it is not
// running or nobody accepted it, ErrProtectedBranchesChanged when the project
// has another list than From by now.
func (s *Store) MakeProtectedBranchesChange(ctx context.Context, owner, thread, id string, c ProtectedBranchesChange) error {
	_, made, err := s.changeThread(ctx, owner, thread, "action."+model.ActionDone, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		now := toMillis(time.Now().UTC())
		if done, err := finishAccepted(ctx, tx, thread, id, now); err != nil || !done {
			return false, err
		}
		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT protected_branches FROM project WHERE id = ?`, c.Project).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
			return false, ErrNotFound
		} else if err != nil {
			return false, err
		}
		if !slices.Equal(decodeProtectedBranches(raw), c.From) {
			return false, ErrProtectedBranchesChanged
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project SET protected_branches = ?, updated_at = ? WHERE id = ?`,
			encodeProtectedBranches(c.To), now, c.Project); err != nil {
			return false, err
		}
		return true, nil
	})
	if err == nil && !made {
		err = ErrActionState
	}
	return err
}
