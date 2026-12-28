package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ErrCriterionChanged refuses to confirm a criterion of a task that is not as
// it was when that was proposed.
var ErrCriterionChanged = errors.New("the task or its definition of done changed meanwhile")

// CriterionConfirmation confirms one criterion of a task's definition of done.
type CriterionConfirmation struct {
	Task, Run string
	Position  int
	// Text is the criterion, and Status the id of the task's last task.status
	// event: with others by now, it is about other work.
	Text   string
	Status int64
	Note   string
	// Agent proposed it. The person on ctx confirms it.
	Agent string
}

// MakeCriterionConfirmation carries out a running action of the owner's thread,
// which a person has accepted, by confirming c. Comparing, writing the verdict
// with its event and marking the action done are one transaction: one still
// running after a crash has changed nothing. ErrActionState when it is not
// running or nobody accepted it, ErrCriterionChanged when the task is no longer
// in review, went on since, has another criterion there or has it confirmed.
func (s *Store) MakeCriterionConfirmation(ctx context.Context, owner, thread, id string, c CriterionConfirmation) error {
	_, made, err := s.changeThread(ctx, owner, thread, "action."+model.ActionDone, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		now := time.Now().UnixMilli()
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = 'done', error = '', updated_at = ?
			WHERE thread_id = ? AND id = ? AND state = 'running' AND decided_at IS NOT NULL`, now, thread, id)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return false, err
		}
		var status, rubric string
		var last int64
		var confirmed bool
		err = tx.QueryRowContext(ctx, `SELECT status, COALESCE(rubric, ''),
				COALESCE((SELECT max(id) FROM event WHERE task_id = task.id AND type = 'task.status'), 0),
				EXISTS (SELECT 1 FROM rubric_check WHERE task_id = task.id AND position = ? AND state = 'pass')
			FROM task WHERE id = ?`, c.Position, c.Task).Scan(&status, &rubric, &last, &confirmed)
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrNotFound
		}
		if err != nil {
			return false, err
		}
		criteria := decodeCriteria(rubric)
		if model.TaskStatus(status) != model.TaskReview || last != c.Status || confirmed ||
			c.Position < 0 || c.Position >= len(criteria) || criteria[c.Position] != c.Text {
			return false, ErrCriterionChanged
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO rubric_check (task_id, position, state, note, updated_at) VALUES (?, ?, 'pass', ?, ?)
			ON CONFLICT(task_id, position) DO UPDATE SET state = excluded.state, note = excluded.note, updated_at = excluded.updated_at`,
			c.Task, c.Position, c.Note, now); err != nil {
			return false, err
		}
		// No by_agent: the person confirmed it, in their own session.
		return true, insertEvent(ctx, tx, model.TimelineEvent{TaskID: c.Task, RunID: c.Run, Type: "rubric.checked",
			Payload: map[string]any{"position": c.Position, "state": model.RubricStatePass, "proposed_by": c.Agent}})
	})
	if err == nil && !made {
		err = ErrActionState
	}
	return err
}
