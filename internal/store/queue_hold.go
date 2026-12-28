package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// SetTaskQueueHold records (hold != nil) or clears (nil) the queue hold of a
// queued task. It reports whether a queued row was changed: a task that left
// queued meanwhile is not touched, because a hold never outlives the queue.
func (s *Store) SetTaskQueueHold(ctx context.Context, id string, hold *model.QueueHold) (bool, error) {
	if id == "" {
		return false, errors.New("store: set task queue hold: id is required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE task SET queue_hold = ? WHERE id = ? AND status = ?`,
		nullString(encodeQueueHold(model.TaskQueued, hold)), id, string(model.TaskQueued))
	if err != nil {
		return false, wrapID("set task queue hold", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("set task queue hold", id, err)
	}
	return n > 0, nil
}

// SwitchTaskResult reports what a task switch changed.
type SwitchTaskResult struct {
	Applied  bool
	Status   model.TaskStatus
	PrevHold *model.QueueHold
}

// SwitchTask moves a task that hit a usage limit to another agent account,
// model and effort, clearing its queue hold and usage-limit marker in one
// guarded update. A done task is never touched. When the task is queued, the
// update only applies while it is still queued and not in flight (the caller
// holds the orchestrator's admission lock).
func (s *Store) SwitchTask(ctx context.Context, id, kind, account, configDir, modelID, effort string, updatedAt time.Time) (SwitchTaskResult, error) {
	if id == "" {
		return SwitchTaskResult{}, errors.New("store: switch task: id is required")
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SwitchTaskResult{}, wrapID("switch task", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	var (
		status, holdJSON string
	)
	err = tx.QueryRowContext(ctx,
		`SELECT status, COALESCE(queue_hold, '') FROM task WHERE id = ?`, id).Scan(&status, &holdJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return SwitchTaskResult{}, wrapID("switch task", id, ErrNotFound)
	}
	if err != nil {
		return SwitchTaskResult{}, wrapID("switch task", id, err)
	}
	if model.TaskStatus(status) == model.TaskDone {
		return SwitchTaskResult{Status: model.TaskStatus(status)}, nil
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE task
		SET agent_kind = ?, agent_account = ?, agent_config_dir = ?,
		    agent_model = ?, agent_effort = ?,
		    queue_hold = NULL, usage_limited = 0, updated_at = ?
		WHERE id = ? AND status = ? AND status != 'done'`,
		kind, nullString(account), nullString(configDir),
		nullString(modelID), nullString(effort),
		toMillis(updatedAt), id, status)
	if err != nil {
		return SwitchTaskResult{}, wrapID("switch task", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return SwitchTaskResult{}, wrapID("switch task", id, err)
	}
	if n == 0 {
		return SwitchTaskResult{Status: model.TaskStatus(status)}, nil
	}
	if err := tx.Commit(); err != nil {
		return SwitchTaskResult{}, wrapID("switch task", id, err)
	}
	return SwitchTaskResult{
		Applied:  true,
		Status:   model.TaskStatus(status),
		PrevHold: decodeQueueHold(holdJSON),
	}, nil
}

// encodeQueueHold serialises a hold for the queue_hold column. Only a queued
// task carries one; anything else stores NULL.
func encodeQueueHold(status model.TaskStatus, hold *model.QueueHold) string {
	if hold == nil || status != model.TaskQueued {
		return ""
	}
	b, err := json.Marshal(hold)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeQueueHold is forgiving: an unreadable value is no hold, which the
// queue re-evaluates on its next pass.
func decodeQueueHold(raw string) *model.QueueHold {
	if raw == "" {
		return nil
	}
	var hold model.QueueHold
	if err := json.Unmarshal([]byte(raw), &hold); err != nil || hold.Reason == "" {
		return nil
	}
	return &hold
}
