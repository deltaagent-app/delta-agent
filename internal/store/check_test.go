package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// queueOneCheckRun queues one execution of check chk for task tsk with the
// given created_at, as if the wall clock read that instant.
func queueOneCheckRun(t *testing.T, s *Store, created time.Time) model.CheckRun {
	t.Helper()
	rows, err := s.QueueCheckRuns(context.Background(), []model.CheckRun{{
		TaskID: "tsk", CheckID: "chk", Name: "verify", Command: "true",
		Source: model.CheckSourceReview, CreatedAt: created,
	}})
	if err != nil {
		t.Fatalf("QueueCheckRuns: %v", err)
	}
	return rows[0]
}

// The wall clock can step backwards between two queues (WSL2 time sync steps
// it back about 0.1 s every 30 s). The execution queued last is still the
// latest one, whatever its created_at says.
func TestLatestCheckRunIsTheLastQueuedWhenTheClockStepsBack(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	first := queueOneCheckRun(t, s, testBase)
	first.Status, first.Reason = model.CheckCancelled, "the task went back to work"
	if ok, err := s.FinishCheckRun(ctx, first); err != nil || !ok {
		t.Fatalf("FinishCheckRun = %v, %v", ok, err)
	}
	second := queueOneCheckRun(t, s, testBase.Add(-100*time.Millisecond))

	latest, err := s.LatestCheckRuns(ctx, "tsk")
	if err != nil {
		t.Fatalf("LatestCheckRuns: %v", err)
	}
	if len(latest) != 1 || latest[0].ID != second.ID || latest[0].Status != model.CheckQueued {
		t.Fatalf("latest = %+v, want only the second execution %s (queued)", latest, second.ID)
	}
}

// Pruning keeps the executions queued last, not the ones with the newest
// created_at.
func TestCheckRunPruneKeepsTheLastQueuedWhenTheClockStepsBack(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	queued := make([]model.CheckRun, 0, keepCheckRuns+1)
	for i := range keepCheckRuns + 1 {
		// Every queue reads an earlier wall clock than the one before.
		queued = append(queued, queueOneCheckRun(t, s, testBase.Add(-time.Duration(i)*time.Second)))
	}
	if _, err := s.GetCheckRun(ctx, queued[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("oldest execution: err = %v, want it pruned", err)
	}
	for _, r := range queued[1:] {
		if _, err := s.GetCheckRun(ctx, r.ID); err != nil {
			t.Fatalf("execution %s was pruned: %v", r.ID, err)
		}
	}
}
