package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Runner pools. A project or task that asks for a pool stores it
// in runner_pool: '' for no pool, else a JSON array of the labels a runner
// must carry ('[]' for any runner).

// EncodeRunnerPool is the runner_pool column of a pool: "" when there is
// none.
func EncodeRunnerPool(pool bool, labels []string) string {
	if !pool {
		return ""
	}
	data, err := json.Marshal(nonNilStrings(labels))
	if err != nil {
		return "[]"
	}
	return string(data)
}

// DecodeRunnerPool reads a runner_pool column. An unreadable value is a pool
// of any runner: the task asked for one, and placing it on any runner is
// closer to that than running it here.
func DecodeRunnerPool(raw string) (pool bool, labels []string) {
	if raw == "" {
		return false, nil
	}
	if err := json.Unmarshal([]byte(raw), &labels); err != nil {
		return true, nil
	}
	if len(labels) == 0 {
		labels = nil
	}
	return true, labels
}

// ErrAlreadyPlaced reports a pooled task that is no longer waiting to be
// placed: it has a runner already, left the queue, or asks for no pool.
var ErrAlreadyPlaced = errors.New("task is not waiting to be placed")

// PlaceTask fixes the runner a pooled task runs on and its folder there,
// before its first start. It changes only a task that asks for a pool, has
// no runner yet and is not starting or running (queued, or stopped before
// it was placed); anything else is ErrAlreadyPlaced, so a second placement
// that won the race is never overwritten.
func (s *Store) PlaceTask(ctx context.Context, taskID, runnerID, repo string) error {
	if taskID == "" || runnerID == "" || repo == "" {
		return errors.New("store: place task: task, runner and folder are required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE task SET runner_id = ?, repo_path = ?, updated_at = ?
		WHERE id = ? AND runner_id = '' AND runner_pool <> ''
		  AND status NOT IN (?, ?, ?, ?)`,
		runnerID, repo, toMillis(time.Now().UTC()), taskID,
		string(model.TaskStarting), string(model.TaskRunning), string(model.TaskNeedsInput), string(model.TaskWaiting))
	if err != nil {
		return wrapID("place task", taskID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return wrapID("place task", taskID, ErrAlreadyPlaced)
	}
	return nil
}
